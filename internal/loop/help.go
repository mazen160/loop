package loop

import (
	"fmt"
	"io"
	"os"
	"strings"
)

const logo = `   .-.         .--->---.    .--->---.    .------.
   | |        /         \  /         \   | .---. \
   | |        ^         v  ^         v   | '---' /
   | '----.   \         /  \         /   | .----'
   '------'    '---<---'    '---<---'    |_|
`

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func colorEnabled(w io.Writer) bool {
	return isTerminal(w) && os.Getenv("TERM") != "dumb" && os.Getenv("NO_COLOR") == ""
}

func writeHelp(w io.Writer, topic string) bool {
	switch topic {
	case "":
		st := styleFor(w)
		fmt.Fprint(w, st.paint("1;36", logo))
		fmt.Fprintf(w, "\n  %s  %s\n", st.bold("Local jobs, on demand or on a schedule."), st.dim(version))
		fmt.Fprint(w, paintOverview(st, overview))
	case "run":
		fmt.Fprint(w, `loop run [-once] <target>

  Run a job's schedule in the foreground. Press Ctrl+C to stop.
  Pass -once to run immediately and return the command's exit status.

  loop run list-home
  loop run -once list-home.yaml
`)
	case "once":
		fmt.Fprint(w, `loop once <target>

  Run a job immediately, even if its schedule is disabled.
  Use loop ls to see your jobs.

  loop once list-home
  loop once list-home.yaml
`)
	case "schedule":
		fmt.Fprint(w, `loop schedule list
loop schedule <enable|disable> <target>

  New jobs do not run on a schedule until you enable them.
  List shows the enabled jobs. An enabled job runs under loop run or the service.
  Enable allows the next scheduled run in an active foreground scheduler.
  Disable pauses future runs while the current command finishes.

  loop schedule list
  loop schedule enable list-home
  loop schedule disable list-home
`)
	default:
		usage, ok := commandUsage[topic]
		if !ok {
			return false
		}
		fmt.Fprintln(w, usage)
	}
	return true
}

var commandUsage = map[string]string{
	"daemon":     "loop daemon\n\nRun all enabled jobs in the foreground and reload changed definitions.",
	"service":    "loop service <enable|disable|status>\nloop service <start|stop|restart|install|uninstall>\n\nManage the current user's launchd or systemd service, which runs every enabled job.\nenable    Install or update the service, start it, and start it at every login\ndisable   Stop the service and keep it from starting at login; the file stays\nstatus    Show whether it is installed, enabled, and running\ninstall is the same as enable. uninstall also removes the service file.",
	"status":     "loop status [<job>] [--json]\n\nShow schedule state, runner health, and the latest result.",
	"env":        "loop env <job> [--show-values]\n\nPrint the effective shell, working directory, and environment.",
	"logs":       "loop logs <job> [-n N] [--failed] [-f]\nloop logs <job> --last\nloop logs <job> --run <run-id>\nloop logs daemon",
	"next":       "loop next <job-or-schedule> [-n N] [--tz <timezone>]\n\nA raw schedule can be a quoted cron expression or an interval such as 'every 90 mins'.",
	"add":        "loop add <id> [--every <duration> | --cron <expr>] [--name <name>] [--notify <condition>] -- <command> [args...]",
	"edit":       "loop edit <job>\n\nValidate a private copy before replacing the job definition.",
	"rm":         "loop rm <job> [--purge]\n\nUse --purge to also delete the job's run history.",
	"ls":         "loop ls\n\nList the saved job definitions.",
	"import":     "loop import crontab [--file <path>] [--prefix <prefix>] [--job <id>]\nloop import crontab --write [--disable-source]\nloop import crontab --restore\nloop import cron.d [<path>...] [--prefix <prefix>] [--job <id>] [--run-as-me] [--write]\n\nPreview by default. Disable the original entry before enabling its imported job.\n\ncron.d reads /etc/crontab, /etc/cron.d, /etc/cron.{hourly,daily,weekly,monthly}\nand /etc/anacrontab, or the files and folders you name, such as ~/.anacrontab.\nJobs that cron runs as another user, such as root, stay in cron unless you pass\n--run-as-me. Loop never edits files in /etc; it tells you what to comment out.",
	"skill":      "loop skill install [--dir <skills-dir>] [--force]\nloop skill print\n\nInstall the loop-skill agent skill into ~/.claude/skills (Claude Code) and\n~/.agents/skills (Codex and other agents). Use --dir for one folder, such as a\nproject's .claude/skills. An identical copy is left alone; --force replaces a\nmodified one. Print writes the embedded SKILL.md to stdout unchanged.",
	"completion": "loop completion <bash|zsh|fish>",
	"version":    "loop version",
}

const overview = `
  Run
    loop run <target>               Run a schedule in the foreground
    loop once <target>              Run once and return the command's exit status

  Schedules
    loop schedule list              List enabled schedules
    loop schedule enable <target>   Resume scheduled runs
    loop schedule disable <target>  Pause scheduled runs

  Inspect
    loop ls                         List saved jobs
    loop next <target>              Preview scheduled times
    loop status [<target>]          Check runner health and recent results
    loop logs <target>              Read run history
    loop env <target>               Inspect the execution environment

  Manage
    loop add <id> -- <command>      Create a YAML job
    loop edit <id>                  Edit and validate a job
    loop rm <id>                    Remove a job
    loop daemon                     Run the supervisor in the foreground
    loop service enable|disable     Run enabled jobs in the background at login
    loop import crontab             Preview migration from crontab
    loop import cron.d              Preview migration from /etc/cron.d and friends
    loop skill install              Teach Claude Code, Codex, and other agents Loop
    loop completion <shell>         Generate shell completion
    loop version                    Show version and commit

  Targets
    list-home                       Job ID: runs ~/.loop/loops/list-home.yaml
    list-home.yaml                  Any YAML file name in ~/.loop/loops/

  Settings ~/.loop/config.yaml    Logs ~/.loop/logs/

  Use loop help <command> for details.
`

// paintOverview bolds section headings, colors command names, and dims their
// descriptions. Plain output is the text unchanged.
func paintOverview(st style, text string) string {
	if !st.on {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "    ") && len(line) > 36:
			lines[i] = "    " + st.cyan(strings.TrimRight(line[4:36], " ")) + strings.Repeat(" ", 36-len(strings.TrimRight(line[:36], " "))) + st.dim(line[36:])
		case strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && !strings.Contains(line, " ~/") && !strings.HasPrefix(line, "  Use "):
			lines[i] = "  " + st.bold(line[2:])
		case strings.HasPrefix(line, "  "):
			lines[i] = st.dim(line)
		}
	}
	return strings.Join(lines, "\n")
}
