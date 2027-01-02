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
	"time"
)

type command struct {
	action string
	target string
}

type application struct {
	home         string
	root         string
	files        files
	stdout       io.Writer
	stderr       io.Writer
	out          style // paints stdout when it is a color terminal
	errOut       style // paints stderr when it is a color terminal
	interactive  bool
	supervising  bool
	system       bool // explicit system mode; no CLI enables it yet
	daemonLog    *daemonLog
	onSuccess    func(string)
	notify       func(context.Context, string, runRecord) error
	settings     runtimeConfig
	stdin        io.Reader
	crontab      func(context.Context, []byte) ([]byte, error)
	user         string              // overrides the current user name in tests
	etc          string              // overrides /etc in tests
	releaseAPI   string              // overrides the latest-release URL in tests
	updateTarget string              // overrides the executable replaced by loop upgrade in tests
	packageOwner func(string) string // overrides package-manager detection in tests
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
	cleanupOldExecutable()
	if len(args) == 0 || helpFlag(args[0]) {
		writeHelp(stdout, "")
		return 0
	}
	switch args[0] {
	case "enable", "disable": // shortcuts for loop schedule enable|disable
		args = append([]string{"schedule"}, args...)
	case "--version", "-v":
		args = []string{"version"}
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
	if topic != "version" && topic != "completion" && topic != "skill" && topic != "upgrade" && topic != "man" {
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
		if guess := suggestCommand(action); guess != "" {
			return command{}, fmt.Errorf("unknown command %q. Did you mean %q?", action, guess)
		}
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
		if enable && !j.hasTrigger() {
			return 1, fmt.Errorf("%s has no schedule to enable; add every:, cron:, on:, or needs: with loop edit %s, or run it now with loop once %s", j.ID, j.ID, j.ID)
		}
		if err := a.updateJobEnabled(cmd.target, enable); err != nil {
			return 1, err
		}
		if !enable {
			fmt.Fprintf(a.stdout, "%s schedule %s\n", j.ID, a.out.yellow("disabled"))
			return 0, nil
		}
		fmt.Fprintf(a.stdout, "%s schedule %s\n", j.ID, a.out.green("enabled"))
		if _, running, err := a.daemonStatus(); err == nil && !running {
			if runner, held, err := a.files.runner(j.ID); err == nil && !(held && runner.Active) {
				fmt.Fprintf(a.stdout, "%s Start one with %s so it runs in the background.\n", a.out.yellow("No runner is active yet."), a.out.bold("loop service enable"))
			}
		}
		return 0, nil
	}

	settings, err := loadSettings(a.root)
	if err != nil {
		return 1, err
	}
	a.settings = settings
	retention, zone := settings.outputRetention, settings.zone
	once := cmd.action == "once"
	if !once && !j.hasTrigger() {
		return 1, fmt.Errorf("%s runs on demand only; run it now with loop once %s", j.ID, j.ID)
	}
	timing, err := j.timing(zone, once)
	if err != nil {
		return 1, fmt.Errorf("%s: %w", j.ID, err)
	}
	if once {
		a.prune(j.ID)
		code, err := a.attempt(ctx, j, "once")
		if err == nil && a.interactive {
			a.summarizeOnce(j.ID)
		}
		return code, err
	}
	if enabled, err := a.syncJobEnabled(j); err != nil {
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

// summarizeOnce tells a person at a terminal how a loop once run ended and
// where its output is kept. It writes to stderr so stdout stays the command's.
func (a application) summarizeOnce(id string) {
	records, err := a.files.history(id, 1, false, "")
	if err != nil || len(records) == 0 {
		return
	}
	r := records[0]
	st := a.errOut
	mark := st.green("✓ " + r.result())
	if r.failed() {
		mark = st.red(fmt.Sprintf("✗ %s (exit %d)", r.result(), r.ExitStatus))
	}
	fmt.Fprintf(a.stderr, "%s %s\n", mark, st.dim(fmt.Sprintf("in %s · recorded · loop logs %s --last", r.duration().Round(time.Millisecond), id)))
}

var commandNames = []string{"run", "once", "schedule", "enable", "disable", "daemon", "service", "status", "env", "logs", "next", "add", "edit", "rm", "ls", "import", "skill", "completion", "version", "upgrade", "man", "help"}

// suggestCommand returns the command closest to a mistyped one, if any is
// within two edits.
func suggestCommand(typed string) string {
	best, bestDistance := "", 3
	for _, name := range commandNames {
		if d := editDistance(typed, name); d < bestDistance {
			best, bestDistance = name, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	// Optimal string alignment: insertions, deletions, substitutions, and
	// swaps of two neighbors each count as one edit, so stauts finds status.
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}
