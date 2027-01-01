---
name: loop-skill
description: Schedule and inspect recurring shell jobs with the Loop CLI (`loop`), a per-user replacement for crontab on macOS and Linux. Use when asked to run something every N minutes or on a cron schedule, add, change, pause, or remove a scheduled job, check whether a job ran or why it failed, read a job's output, move crontab entries to Loop, or when the user mentions Loop or `loop`.
---

# loop-skill: scheduled jobs with Loop

Loop runs shell jobs defined as YAML files in `~/.loop/loops/<id>.yaml`. A job runs on demand (`loop once`), in a foreground scheduler (`loop run`), or under the per-user background service that runs every enabled job. Each run is recorded with its exit status, stdout, and stderr.

## Look before acting

These commands only read state. Run them freely.

| Question | Command |
| --- | --- |
| What jobs exist? | `loop ls` |
| Is everything running and healthy? | `loop status --json` (exit 1 means something needs attention) |
| One job in detail | `loop status <id>` |
| Recent runs | `loop logs <id> -n 20`, `loop logs <id> --failed` |
| Output of the last run | `loop logs <id> --last` |
| When does it run next? | `loop next <id>`, or check an expression first with `loop next "0 9 * * 1-5"` or `loop next "every 90 mins"` |
| What environment does it get? | `loop env <id>` (likely secrets are redacted) |
| Is the background service up? | `loop service status`, `loop logs daemon` |
| What would a crontab migration do? | `loop import crontab` (preview only) |
| What about /etc/cron.d, cron.daily or anacron? | `loop import cron.d` (preview only; root jobs stay in cron) |

## Create a job

```sh
loop add backup-notes --every "1 hour" --name "Back up notes" -- "rsync -a ~/notes/ /Volumes/backup/notes/"
loop once backup-notes
loop logs backup-notes --last
```

- One argument after `--` is a shell command line. Several arguments are treated as separate words and quoted.
- Use `--cron "<five fields>"` instead of `--every` for calendar schedules. Use `--notify failure|success|change|always` for desktop notifications.
- Always run `loop once <id>` after creating a job and show the user the result before relying on the schedule.
- New jobs are `disabled`: they run only on demand. Once the user wants the schedule, run `loop schedule enable <id>`.
- An enabled job runs only while a runner is active. Check `loop status <id>`. If it shows `no runner`, tell the user and offer `loop service enable`.

For options `loop add` does not cover, write the YAML file directly, then confirm it parses with `loop next <id>` or `loop ls`:

```yaml
id: backup-notes            # must match the filename
name: Back up notes
run: rsync -a ~/notes/ /Volumes/backup/notes/
every: hourly               # 30 mins, 2 hours, daily, weekly; or cron: "0 2 * * *"
timezone: America/Vancouver # optional, IANA name
workdir: ~/notes            # default: home directory
env:
  PATH: /opt/homebrew/bin:/usr/bin:/bin
timeout: 15 mins
retries: 2
retry-delay: 1 min
catch-up: true              # run once after missed occurrences
on: [login, wake]           # optional event triggers
enabled: true               # declarative schedule state; daemon picks up edits
needs: [fetch-data]         # optional job IDs that must succeed first
notify: true
notify-condition: change
```

Unknown keys are rejected. The file must not be writable by group or others: create it with mode 0600 or 0644. Do not use `loop edit`; it opens an interactive editor. After writing or changing a file, run `loop status`: it validates every job file, including a missing shell or `workdir`, and names the file for each problem.

The Loop source has 50 ready-made jobs in `examples/` (backups, cleanup, monitoring, reports). Start from the closest one when the user describes a common cron task.

## Environment

Jobs do not inherit the user's shell. They get `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `LANG`, `PWD`, and a fixed `PATH`. A command that works in the terminal but fails in Loop usually needs a `PATH` entry or another variable under `env`, or `login-shell: true`. Compare with `loop env <id>`.

## Diagnose a failure

1. `loop status <id>`: state, runner, latest results.
2. `loop logs <id> --failed`, then `loop logs <id> --run <run-id>` for full output.
3. Results: `failed` (non-zero exit), `timeout` (exit 124), `interrupted`, `skipped` (previous run still active), `missed` (the machine was asleep or no runner was active), `unknown` (the runner stopped mid-run).
4. `loop env <id>` when the command cannot find a program or file.

## Ask the user before

- `loop service enable`, `disable`, `install`, `uninstall`, `start`, `stop`, or `restart`. These change the user's launchd or systemd setup.
- `loop import crontab --write`, `--disable-source`, or `--restore`. The last two rewrite the user's crontab.
- `loop import cron.d --write` or `--run-as-me`. Never edit files in `/etc` for the user; tell them which line to comment out.
- `loop rm <id>`, and especially `loop rm <id> --purge`, which deletes run history.
- `loop schedule disable` or `enable` for a job the user did not name.
- Changing the `run` command or schedule of an existing job.

Several of these commands ask for confirmation on stdin. Never answer that prompt by piping input unless the user approved that exact action.

## Never

- Put tokens, passwords, or API keys in job files, `env`, or `notify-webhook` URLs that the user did not provide for that purpose. Point the job at the user's own secret store instead.
- Run `loop env --show-values` unless the user asks for the values.
- Edit files under `~/.loop/state/` or `~/.loop/logs/`. Use the CLI.
