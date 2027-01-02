package loop

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"
)

func roadmapCommand(name string) bool {
	return slices.Contains([]string{"daemon", "service", "status", "env", "logs", "next", "add", "edit", "rm", "ls", "import", "skill", "completion", "version", "upgrade", "man"}, name)
}

func commandFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

// Keep standard flag semantics while accepting options on either side of a
// job target. A double dash ends option parsing.
func options(flags *flag.FlagSet, args []string) ([]string, error) {
	var switches, targets []string
	for i := 0; i < len(args); i++ {
		value := args[i]
		if value == "--" {
			targets = append(targets, args[i+1:]...)
			break
		}
		if helpFlag(value) {
			return nil, flag.ErrHelp
		}
		if !strings.HasPrefix(value, "-") || value == "-" {
			targets = append(targets, value)
			continue
		}
		switches = append(switches, value)
		name, _, inline := strings.Cut(strings.TrimLeft(value, "-"), "=")
		item := flags.Lookup(name)
		if item == nil {
			return nil, fmt.Errorf("%w: unknown option %s", errUsage, value)
		}
		if boolean, ok := item.Value.(interface{ IsBoolFlag() bool }); !inline && !(ok && boolean.IsBoolFlag()) {
			i++
			if i == len(args) {
				return nil, fmt.Errorf("%w: %s requires a value", errUsage, value)
			}
			switches = append(switches, args[i])
		}
	}
	if err := flags.Parse(switches); err != nil {
		return nil, fmt.Errorf("%w: %v", errUsage, err)
	}
	return targets, nil
}

func oneTarget(targets []string, name string) (string, error) {
	if len(targets) != 1 || targets[0] == "" {
		return "", fmt.Errorf("%w: %s requires one target", errUsage, name)
	}
	return targets[0], nil
}

func (a application) runRoadmap(ctx context.Context, args []string) (int, error) {
	name, args := args[0], args[1:]
	if slices.Contains([]string{"status", "env", "next", "add", "edit", "ls", "import"}, name) {
		settings, err := loadSettings(a.root)
		if err != nil {
			return 1, err
		}
		a.settings = settings
	}
	switch name {
	case "daemon":
		flags := commandFlags(name)
		hidden := flags.Bool("hidden", false, "hide the console window (Windows)")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		if len(targets) != 0 {
			return 2, fmt.Errorf("%w: daemon takes no arguments", errUsage)
		}
		if isRootUser() {
			return 1, errors.New("run the daemon as the user who owns the jobs")
		}
		if *hidden {
			hideConsoleWindow()
		}
		return 0, a.daemon(ctx, 5*time.Second)
	case "service":
		if isRootUser() {
			return 1, errors.New("run the service command as the user who owns the jobs")
		}
		action, err := oneTarget(args, name)
		if err != nil {
			return 2, err
		}
		if !slices.Contains([]string{"enable", "disable", "install", "uninstall", "start", "stop", "restart", "status"}, action) {
			return 2, fmt.Errorf("%w: unknown service action %q", errUsage, action)
		}
		binary, err := os.Executable()
		if err != nil {
			return 1, err
		}
		return 0, a.service(ctx, a.manager(runtime.GOOS, binary), action)
	case "status":
		flags := commandFlags(name)
		jsonOutput := flags.Bool("json", false, "machine-readable output")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		if len(targets) > 1 {
			return 2, fmt.Errorf("%w: status takes at most one job", errUsage)
		}
		target := ""
		if len(targets) == 1 {
			target = targets[0]
		}
		return a.status(target, *jsonOutput)
	case "env":
		flags := commandFlags(name)
		show := flags.Bool("show-values", false, "include likely secret values")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		target, err := oneTarget(targets, name)
		if err != nil {
			return 2, err
		}
		return 0, a.printEnvironment(target, *show)
	case "logs":
		flags := commandFlags(name)
		count := flags.Int("n", 20, "number of recent runs")
		failed := flags.Bool("failed", false, "failed runs")
		last := flags.Bool("last", false, "latest output")
		follow := flags.Bool("f", false, "follow runs")
		id := flags.String("run", "", "output from a run ID")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		target, err := oneTarget(targets, name)
		if err != nil {
			return 2, err
		}
		if *count < 1 || *count > 10000 || *last && *id != "" || *follow && (*last || *id != "") {
			return 2, fmt.Errorf("%w: use a positive count up to 10000 and one output selection", errUsage)
		}
		return 0, a.logs(ctx, target, *count, *failed, *last, *follow, *id)
	case "next":
		flags := commandFlags(name)
		count := flags.Int("n", 5, "number of occurrences")
		zone := flags.String("tz", "", "schedule timezone")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		target, err := oneTarget(targets, name)
		if err != nil {
			return 2, err
		}
		if *count < 1 || *count > 10000 {
			return 2, fmt.Errorf("%w: count must be between 1 and 10000", errUsage)
		}
		return 0, a.next(target, *zone, *count, time.Now())
	case "add":
		return 0, a.addJob(args)
	case "edit":
		target, err := oneTarget(args, name)
		if err != nil {
			return 2, err
		}
		return 0, a.editJob(ctx, target)
	case "rm":
		flags := commandFlags(name)
		purge := flags.Bool("purge", false, "also remove run history")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		target, err := oneTarget(targets, name)
		if err != nil {
			return 2, err
		}
		return 0, a.removeJob(target, *purge, a.interactive)
	case "ls":
		if len(args) == 1 && args[0] == "--ids" {
			return 0, a.listJobs(true)
		}
		if len(args) == 1 && args[0] == "--json" {
			return 0, a.listJobsJSON()
		}
		if len(args) != 0 {
			return 2, fmt.Errorf("%w: ls takes no arguments except --json", errUsage)
		}
		return 0, a.listJobs(false)
	case "import":
		if runtime.GOOS == "windows" {
			return 1, errors.New("cron import is not supported on Windows; use Task Scheduler")
		}
		if len(args) > 0 && args[0] == "cron.d" {
			return 0, a.importCronD(args)
		}
		return 0, a.importCrontab(ctx, args)
	case "skill":
		return a.skill(args)
	case "completion":
		target, err := oneTarget(args, name)
		if err != nil {
			return 2, err
		}
		return 0, a.completion(target)
	case "upgrade":
		flags := commandFlags(name)
		check := flags.Bool("check", false, "only report whether an update is available")
		force := flags.Bool("force", false, "reinstall the latest release or override package-manager detection")
		rollback := flags.Bool("rollback", false, "restore the previous binary backup")
		targets, err := options(flags, args)
		if err != nil {
			return 2, err
		}
		if len(targets) != 0 {
			return 2, fmt.Errorf("%w: upgrade takes no arguments", errUsage)
		}
		if *rollback && *check {
			return 2, fmt.Errorf("%w: use either --check or --rollback", errUsage)
		}
		return 0, a.upgrade(ctx, *check, *force, *rollback)
	case "man":
		if len(args) != 0 {
			return 2, fmt.Errorf("%w: man takes no arguments", errUsage)
		}
		_, err := fmt.Fprint(a.stdout, manPage)
		return 0, err
	case "version":
		if len(args) != 0 {
			return 2, fmt.Errorf("%w: version takes no arguments", errUsage)
		}
		fmt.Fprintf(a.stdout, "loop %s (%s)\n", buildVersion(), versionCommit())
		return 0, nil
	}
	return 2, errors.New("unknown command")
}
