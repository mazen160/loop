package loop

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

type command struct {
	action string
	target string
}

type application struct {
	home        string
	root        string
	files       files
	stdout      io.Writer
	stderr      io.Writer
	out         style // paints stdout when it is a color terminal
	errOut      style // paints stderr when it is a color terminal
	interactive bool
	supervising bool
	daemonLog   *daemonLog
	notify      func(context.Context, string, runRecord) error
	settings    runtimeConfig
	stdin       io.Reader
	crontab     func(context.Context, []byte) ([]byte, error)
	user        string // overrides the current user name in tests
	etc         string // overrides /etc in tests
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || helpFlag(args[0]) {
		writeHelp(stdout, "")
		return 0
	}
	topic := args[0]
	if topic == "help" {
		switch len(args) {
		case 1:
			topic = ""
		case 2:
			topic = args[1]
		default:
			return usageError(stderr, "", errors.New("help takes one command name"))
		}
		if writeHelp(stdout, topic) {
			return 0
		}
		return usageError(stderr, "", fmt.Errorf("no help for %q", topic))
	}
	if len(args) == 2 && helpFlag(args[1]) ||
		(topic == "schedule" || topic == "service" || topic == "import" || topic == "skill") && len(args) == 3 && helpFlag(args[2]) {
		if writeHelp(stdout, topic) {
			return 0
		}
	}

	var cmd command
	var err error
	advanced := roadmapCommand(topic)
	if !advanced {
		cmd, err = parseCommand(args)
	}
	if errors.Is(err, flag.ErrHelp) {
		writeHelp(stdout, topic)
		return 0
	}
	if err != nil {
		return usageError(stderr, topic, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "loop:", err)
		return 1
	}
	if !filepath.IsAbs(home) {
		fmt.Fprintln(stderr, "loop: the home directory must be an absolute path")
		return 1
	}
	a := newApplication(home, stdout, stderr)
	if topic != "version" && topic != "completion" && topic != "skill" {
		if err := a.ensureSetup(); err != nil {
			a.report(err)
			return 1
		}
	}
	var code int
	if advanced {
		code, err = a.runRoadmap(ctx, args)
	} else {
		code, err = a.run(ctx, cmd)
	}
	if errors.Is(err, flag.ErrHelp) {
		writeHelp(stdout, topic)
		return 0
	}
	if errors.Is(err, errUsage) {
		return usageError(stderr, topic, err)
	}
	if err != nil {
		a.report(err)
		if code == 0 {
			code = 1
		}
	}
	if ctx.Err() != nil {
		return 128 + int(interruptSignal(ctx))
	}
	return code
}

func helpFlag(arg string) bool {
	return arg == "-h" || arg == "--help"
}

func parseCommand(args []string) (command, error) {
	action := args[0]
	targets := args[1:]
	switch action {
	case "run":
		flags := flag.NewFlagSet("run", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		once := flags.Bool("once", false, "run the job once")
		if err := flags.Parse(targets); err != nil {
			return command{}, err
		}
		targets = flags.Args()
		if *once {
			action = "once"
		}
	case "once":
	case "schedule":
		if len(targets) > 0 && targets[0] == "list" {
			if len(targets) != 1 {
				return command{}, errors.New("schedule list takes no arguments")
			}
			return command{action: "list"}, nil
		}
		if len(targets) == 0 || (targets[0] != "enable" && targets[0] != "disable") {
			return command{}, errors.New("schedule requires list, enable, or disable")
		}
		action, targets = targets[0], targets[1:]
	default:
		return command{}, fmt.Errorf("unknown command %q", action)
	}
	if len(targets) != 1 || targets[0] == "" {
		return command{}, fmt.Errorf("%s requires one job ID or template", args[0])
	}
	return command{action: action, target: targets[0]}, nil
}

func usageError(w io.Writer, topic string, err error) int {
	fmt.Fprintln(w, styleFor(w).red("loop:"), err)
	if roadmapCommand(topic) {
		fmt.Fprintf(w, "Try 'loop %s --help'.\n", topic)
		return 2
	}
	switch topic {
	case "run", "once", "schedule":
		fmt.Fprintf(w, "Try 'loop %s --help'.\n", topic)
	default:
		fmt.Fprintln(w, "Try 'loop --help'.")
	}
	return 2
}

func newApplication(home string, stdout, stderr io.Writer) application {
	var mu sync.Mutex
	root := filepath.Join(home, ".loop")
	return application{
		home: home,
		root: root,
		files: files{
			stateDir: filepath.Join(root, "state"),
			logDir:   filepath.Join(root, "logs"),
		},
		stdout:      lockedWriter{mu: &mu, w: stdout},
		stderr:      lockedWriter{mu: &mu, w: stderr},
		out:         styleFor(stdout),
		errOut:      styleFor(stderr),
		interactive: isTerminal(stderr),
		notify:      desktopNotify,
		stdin:       os.Stdin,
	}
}

func (a application) run(ctx context.Context, cmd command) (int, error) {
	if cmd.action == "list" {
		return 0, a.listSchedules()
	}
	j, err := loadJob(a.root, cmd.target)
	if err != nil {
		return 1, err
	}
	if cmd.action == "enable" || cmd.action == "disable" {
		enable := cmd.action == "enable"
		if err := a.files.setEnabled(j.ID, enable); err != nil {
			return 1, err
		}
		state := "disabled"
		if enable {
			state = "enabled"
		}
		fmt.Fprintf(a.stdout, "%s schedule %s\n", j.ID, state)
		return 0, nil
	}

	settings, err := loadSettings(a.root)
	if err != nil {
		return 1, err
	}
	a.settings = settings
	retention, zone := settings.outputRetention, settings.zone
	once := cmd.action == "once"
	timing, err := j.timing(zone, once)
	if err != nil {
		return 1, fmt.Errorf("%s: %w", j.ID, err)
	}
	if once {
		a.prune(j.ID)
		return a.attempt(ctx, j, "once")
	}
	if enabled, err := a.files.enabled(j.ID); err != nil {
		return 1, err
	} else if !enabled {
		return 1, fmt.Errorf("%s is not enabled; run loop schedule enable %s first, or loop once %s to run it now", j.ID, j.ID, j.ID)
	}
	return 0, a.schedule(ctx, j, timing, retention)
}

func (a application) report(err error) {
	if a.daemonLog != nil {
		a.daemonLog.print(err.Error())
	}
	fmt.Fprintln(a.stderr, a.errOut.red("loop:"), err)
}
