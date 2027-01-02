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
		fmt.Fprintf(w, "\n  %s  %s\n", st.bold("Local jobs, on demand or on a schedule."), st.dim(buildVersion()))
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
	case "schedule", "enable", "disable":
		fmt.Fprint(w, `loop schedule list
loop schedule <enable|disable> <target>

  New jobs do not run on a schedule until you enable them.
  List shows the enabled jobs. An enabled job runs under loop run or the service.
  Enable allows the next scheduled run in an active foreground scheduler.
  Disable pauses future runs while the current command finishes.

  loop enable and loop disable are shortcuts for the same commands.

  loop schedule list
  loop enable list-home
  loop disable list-home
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
	"daemon": `loop daemon

  Run every enabled job in the foreground, reloading changed job files every
  5 seconds. This is what the background service runs. Press Ctrl+C to stop.

  loop daemon`,
	"service": `loop service <enable|disable|status>
loop service <start|stop|restart|install|uninstall>

  Manage your user's launchd (macOS) or systemd (Linux) service, which runs
  every enabled job in the background. No root needed.

  enable     Install or update the service, start it, and start it at login
  disable    Stop it and keep it from starting at login; the file stays
  status     Show whether it is installed, enabled, and running
  uninstall  Disable it and remove the service file
  install is the same as enable.

  loop service enable
  loop service status`,
	"status": `loop status [<job>] [--json]

  Check every job file, whether a runner is active, and each job's last result
  and next run. Exits 1 when something needs attention, so it works in scripts.
  With a job, also shows its recent runs.

  --json  Machine-readable output

  loop status
  loop status backup-notes`,
	"env": `loop env <job> [--show-values]

  Print the shell, working directory, and environment a job runs with. Values
  whose names look secret (TOKEN, KEY, PASSWORD, ...) are hidden.

  --show-values  Show hidden values too

  loop env backup-notes`,
	"logs": `loop logs <job> [-n N] [--failed] [-f]
loop logs <job> --last
loop logs <job> --run <run>
loop logs daemon

  List a job's recent runs, or print the output of one run.

  -n N       How many runs to list (default 20)
  --failed   List only failed runs
  -f         Keep listing new runs as they finish
  --last     Print the latest run's stdout and stderr
  --run ID   Print one run's output; the short ID from the list works

  loop logs backup-notes
  loop logs backup-notes --last
  loop logs daemon`,
	"next": `loop next <job-or-schedule> [-n N] [--tz <timezone>]

  Preview when a job, or any schedule you type, will run next.

  -n N           How many runs to show (default 5)
  --tz ZONE      Use an IANA timezone such as America/Vancouver

  loop next backup-notes
  loop next "every 90 mins"
  loop next "0 9 * * 1-5" --tz Europe/London`,
	"add": `loop add <id> [--every <interval> | --cron <expr>] [--name <name>] [--notify <when>] -- <command>

  Create a job file in ~/.loop/loops/<id>.yaml. New jobs never run on a
  schedule until you enable them. Quote a command that uses &&, pipes, or
  redirects, or it will be split by your shell first.

  --every     An interval: 30 mins, 2 hours, hourly, daily, 90s
  --cron      A five-field cron expression, such as "0 9 * * 1-5"
  --name      A display name (defaults to the ID)
  --notify    Notify on failure, success, change, or always

  loop add hello -- echo hello
  loop add backup --every "1 hour" -- 'rsync -a ~/notes/ /Volumes/backup/notes/'
  loop add report --cron "0 9 * * 1-5" --notify failure -- ./bin/report`,
	"edit": `loop edit <job>

  Open a job in $VISUAL or $EDITOR. Loop checks your changes before saving and
  offers to reopen the editor if something is wrong, so a typo never breaks a
  running job.

  loop edit backup-notes`,
	"rm": `loop rm <job> [--purge]

  Remove a job file. Its run history stays unless you pass --purge. Asks first
  when run in a terminal.

  --purge  Also delete the job's run history

  loop rm hello
  loop rm hello --purge`,
	"ls": `loop ls [--json]

  List saved jobs with their schedules and descriptions.

  --json  Machine-readable output, including whether each job is enabled

  loop ls`,
	"import": `loop import crontab [--file <path>] [--prefix <prefix>] [--job <id>]
loop import crontab --write [--job <id>] [--disable-source]
loop import crontab --restore
loop import cron.d [<path>...] [--prefix <prefix>] [--job <id>] [--run-as-me] [--write]

  Move cron jobs into Loop one at a time. Without --write it only previews.

  --write           Stage the jobs as disabled Loop jobs
  --job ID          Act on one job from the preview
  --disable-source  Comment out the original crontab line (backed up first)
  --restore         Undo the last --disable-source
  --prefix P        Prefix the generated job IDs
  --run-as-me       Import system jobs that cron runs as another user

  cron.d reads /etc/crontab, /etc/cron.d, /etc/cron.{hourly,daily,weekly,monthly}
  and /etc/anacrontab, or the files you name. Loop never edits files in /etc.

  loop import crontab
  loop import crontab --write --job backup-sh-2e2fdd6d
  loop import crontab --write --disable-source --job backup-sh-2e2fdd6d`,
	"skill": `loop skill install [--dir <skills-dir>] [--force]
loop skill print

  Install the loop-skill agent skill into ~/.claude/skills (Claude Code) and
  ~/.agents/skills (Codex and other agents), so they can manage jobs for you.

  --dir DIR  Install into one folder, such as a project's .claude/skills
  --force    Replace a copy you modified
  print      Write the skill's SKILL.md to stdout

  loop skill install`,
	"completion": `loop completion <bash|zsh|fish|powershell>

  Print a shell completion script.

  loop completion zsh > "${fpath[1]}/_loop"
  loop completion bash > ~/.local/share/bash-completion/completions/loop
  loop completion fish > ~/.config/fish/completions/loop.fish
  loop completion powershell > loop.ps1`,
	"version": `loop version

  Print the version and commit. loop --version and loop -v do the same.`,
	"upgrade": `loop upgrade [--check] [--rollback] [--force]

  Download the latest release for this OS and architecture, verify its
  SHA-256 checksum against SHA256SUMS, back up and replace the running binary,
  and restart the managed service when one is installed. Package-managed
  installs (dpkg, rpm, apk, Homebrew, Nix, Scoop, system directories) are
  refused unless --force is passed. go install builds report their module
  version.

  --check     Only report whether an update is available
  --rollback  Restore the previous binary backup
  --force     Reinstall even if current, or override package-manager detection

  loop upgrade --check
  loop upgrade
  loop upgrade --rollback`,
	"man": `loop man

  Print the loop(1) manual page source in roff format.`,
}

const overview = `
  Run
    loop run <target>               Run a schedule in the foreground
    loop once <target>              Run once and return the command's exit status

  Schedules
    loop schedule list              List enabled schedules
    loop enable <target>            Turn on a job's schedule
    loop disable <target>           Pause a job's schedule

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
    loop upgrade [--check|--rollback] Update the binary or restore the backup
    loop man                        Print the manual page source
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
