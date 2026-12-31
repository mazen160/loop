# Loop

Loop runs your shell jobs on a schedule on macOS and Linux, without crontab. Each job is a YAML file in `~/.loop/loops/`. Loop shows upcoming runs, live scheduler state, and the outcome of every run, and moves existing crontab entries over one at a time.

- Named jobs with plain-language intervals (`every: 30 mins`) or five-field `cron`.
- Runs after you close the terminal through a per-user service (launchd or systemd).
- Run history in JSONL with exit status, duration, stdout, and stderr per run.
- A fixed, inspectable environment so a job that passes `loop once` behaves the same on schedule.
- Timeouts, retries with backoff, catch-up after sleep, login and wake triggers, and notifications.
- Crontab and system cron import previews with a reversible per-job cutover.

## Install

With Homebrew:

```sh
brew install mazen160/tap/loop
```

From a release archive or with Go:

```sh
go install github.com/mazen160/loop/cmd/loop@latest
```

Build from a checkout:

```sh
go build -o bin/loop ./cmd/loop
```

The first command that needs `~/.loop` creates it with `loops/`, `logs/`, and `state/` (owner-only), a commented `config.yaml`, and the example job `list-home`.

## Quickstart

```sh
loop once list-home               # run the starter job and read its output
loop add hello --every "1 min" --name "Say hello" -- 'printf "%s\n" hello'
loop once hello                   # test it before scheduling
loop logs hello --last            # its stdout and stderr
loop schedule enable hello        # allow scheduled runs
loop service enable               # run enabled jobs in the background at login
loop status                       # runner health and the latest results
```

New jobs are disabled until you enable their schedule. Once enabled they run under `loop service` (or `loop run <job>` in the foreground) while a runner is active. `loop status` says whether one is.

A one-off job needs no schedule at all:

```sh
loop add report -- ./bin/report
loop once report
```

## Demo

`scripts/demo.sh` runs a quickstart in a throwaway home, including an intentionally failing job:

```sh
bash scripts/demo.sh
```

```
$ ./bin/loop once hello
hello

$ ./bin/loop logs hello --last
20261231T190207.982347739Z-sit2sm  ok  exit 0

stdout
hello

stderr

$ ./bin/loop once oops
broken

$ ./bin/loop logs oops --last
20261231T190208.040052525Z-mm3kg3  failed  exit 1

stdout

stderr
broken

$ ./bin/loop status hello
daemon   stopped

JOB    SCHEDULE     STATE      LAST RUN      RESULT  NEXT
hello  Every 1 min  no runner  Dec 31 12:02  ok      -
```

## Job files

One job per file, `~/.loop/loops/<id>.yaml`. The filename stem is the job `id`, and `id` must match it. Files must be writable only by their owner.

```yaml
id: backup-notes
name: Back up notes
description: Mirror notes to the backup drive.
run: rsync -a ~/notes/ /Volumes/backup/notes/
every: "1 hour"            # or cron: "0 9 * * 1-5"
timezone: America/Vancouver
workdir: ~/notes
shell: /bin/bash
login-shell: false
env:
  APP_ENV: production
timeout: "15 mins"
retries: 2
retry-delay: "30 seconds"
catch-up: true
on: [login, wake]
notify: true
notify-condition: failure
notify-command: 'printf "%s\n" "$LOOP_RESULT"'
notify-webhook: https://example.com/hook
notify-include-output: false
```

- `id`, `name`, and `run` are required. Unknown keys, invalid IDs, and files whose `id` does not match the filename are rejected. Hidden files are ignored (`loop edit` keeps its copy there).
- **Schedule.** Use `every`, or `cron`, or `on`, or a schedule plus `on`. A one-off job may omit all of them.
  - `every` accepts an amount and unit (`30 secs`, `5 mins`, `2 hours`, `3 days`, `2 weeks`, `1 month`, in singular, plural, or short forms), a bare unit (`minute`, `hour`, `day`), a period word (`hourly`, `daily`, `weekly`, `monthly`), or a Go duration (`90s`, `1h30m`). A month is 30 days; use `cron` for calendar months. Intervals measure elapsed time.
  - `cron` is a five-field expression with the timezone set separately. Preview with `loop next`.
  - `on` lists `login` and `wake` events. `wake` fires after a detected sleep gap. `login` runs once per login, falling back to once per boot.
  - `timezone` is an IANA name such as `America/Vancouver`; used for cron. Otherwise `config.yaml`, then the machine timezone.
- **Execution.** `workdir` (default `$HOME`), `shell` (default `/bin/bash`), `login-shell: true` to run it as a login shell, and `env` for extra variables. `~` and `$HOME` expand in `workdir`, `shell`, and `env` values. `timeout` sends SIGTERM to the process group, waits, then SIGKILL, recording exit status 124. `retries` retries failed or timed attempts (not interrupts) with a delay that doubles each attempt, capped at one hour or `retry-delay`. Each attempt is recorded; notifications fire once on the final result.
- **Missed runs.** Missed occurrences are recorded as `missed`. `catch-up: true` runs at most once after a gap. An attempt interrupted by a crash is recorded as `unknown` and never replayed.
- **Notifications.** `notify: true` shows a desktop notification on macOS; Linux ignores it, so use `notify-command` (for example with `notify-send`). `notify-condition` is `failure` (default), `success`, `change`, or `always`. `notify-command` runs your shell command with `LOOP_JOB_ID`, `LOOP_RESULT`, `LOOP_EXIT_STATUS`, `LOOP_RUN_ID`, and `LOOP_DURATION_MS` (10 second limit). `notify-webhook` POSTs JSON metadata; set `notify-include-output: true` to include stdout and stderr. Notification failures go to stderr and the daemon log and never change the run's status.

Example `~/.loop/config.yaml`:

```yaml
timezone: America/Vancouver
history-retention: "90 days"   # run summaries
output-retention: "1 day"      # stdout and stderr
env:
  PATH: /opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin
```

`logs-retention` is accepted as an alias for `output-retention`. Pruning keeps the summary and marks the output as expired, then removes the record once history expires.

## Environment

Jobs do not inherit your shell. Scheduled runs and `loop once` share a base environment of `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `LANG`, `PWD`, and a fixed `PATH` (`/opt/homebrew/bin` first on Apple Silicon, then `/usr/local/bin:/usr/bin:/bin`). `LANG` and `TMPDIR` come from Loop's own environment when set, defaulting to `C.UTF-8` and `/tmp`. Global `env` from `config.yaml` applies next and the job's `env` wins last.

A job that relied on `SSH_AUTH_SOCK`, `AWS_PROFILE`, or a custom `PATH` entry from your shell profile needs that variable under `env` or `login-shell: true`. Run `loop env <job>` to see exactly what a job receives; values whose names contain `TOKEN`, `SECRET`, `KEY`, `PASSWORD`, or `CREDENTIAL` are redacted unless you pass `--show-values`.

## Run history

Each attempt appends a record to `~/.loop/logs/<job>.jsonl` with run ID, job ID, trigger, UTC times, duration, attempt, exit status, and up to 64 KiB each of stdout and stderr. Results:

| Result | Meaning |
| --- | --- |
| `ok` / `failed` | Finished with exit 0 or non-zero |
| `timeout` | Hit `timeout`, exit status 124 |
| `interrupted` | Received a signal |
| `skipped` | Previous attempt was still active |
| `missed` | The machine was asleep or no runner was active |
| `unknown` | The runner stopped mid-run |

`loop logs <job>` shows the last 20 runs, `--failed` filters failures, `--last` or `--run <id>` prints output, `-f` follows new runs, and `loop logs daemon` reads the supervisor log. The supervisor writes `~/.loop/logs/daemon.log` (1 MiB, one rotation).

## Background service

`loop service enable` installs the user service and starts it at login: a `LaunchAgent` (`~/Library/LaunchAgents/loop.daemon.plist`) on macOS or a user systemd unit (`~/.config/systemd/user/loop.service`) on Linux. The unit runs `loop daemon`, which supervises every enabled job, reloads changed definitions every 5 seconds, keeps the last valid version of a job with a bad edit, and shares per-job locks with `loop run` and `loop once`.

```sh
loop service status          # installed, enabled at login, running
loop service disable         # stop and keep it from starting at login
loop service restart         # start|stop|restart|install|uninstall also exist
```

`loop daemon` runs the same supervisor in the foreground without installing anything. `loop service` prompts before changing anything. On Linux without a user systemd instance, install fails with a message suggesting `loop daemon` under your own supervisor.

## Move off crontab

Preview is read-only and shows each source line, the proposed job ID and timing, and why anything is blocked or kept in cron.

```sh
loop import crontab                            # preview your crontab
loop import crontab --write --job <id>         # stage one job, disabled
loop once <id>                                 # verify it
loop import crontab --write --disable-source --job <id>   # show the diff, confirm, back up, comment out the entry
loop schedule enable <id>                      # let Loop take over
loop import crontab --restore                  # undo the cutover (checks for intervening edits)
```

`@hourly`/`@daily`/etc. map to five-field cron, `@reboot` becomes `on: [login]` (marked as an approximation), `SHELL`/`PATH`/`CRON_TZ`/`TZ`/other assignments apply to the lines after them, and `MAILTO` maps to a failure notification (on Linux it is flagged as dropped instead, because desktop notifications are macOS only). Unescaped `%`, system-style user fields, and anything else without a tested equivalent is marked for manual review. Imported jobs get stable IDs, so repeating an import finds the same jobs and reports local edits. Backups are written to `~/.loop/state/crontab.backup.*`.

For system cron files:

```sh
loop import cron.d                             # /etc/crontab, /etc/cron.d/*, cron.{hourly,daily,weekly,monthly}/*, /etc/anacrontab
loop import cron.d ~/.anacrontab               # or files and folders you name
loop import cron.d --write --run-as-me         # stage eligible jobs disabled
```

Lines for another user (usually root) stay in cron unless you pass `--run-as-me`. Run-parts scripts become `every: hourly/daily/weekly/monthly` jobs with catch-up on (except hourly). Anacron entries become `every: <period>` jobs with catch-up on; per-entry start delays, `RANDOM_DELAY`, and `START_HOURS_RANGE` are dropped and reported. Loop never edits `/etc`; `--write` tells you which line to comment out or script to remove. Hidden files, editor backups, and package leftovers (`.dpkg-old`, `.rpmnew`) are skipped as cron skips them.

## Commands

| Command | Behavior |
| --- | --- |
| `loop once <job>` / `loop run -once <job>` | Run now, write a result, return the child's exit status |
| `loop run <job>` | Run one job's schedule in the foreground |
| `loop schedule list` | List enabled schedules |
| `loop schedule enable <job>` / `disable <job>` | Persist schedule enablement |
| `loop daemon` | Supervise all enabled jobs in the foreground |
| `loop service <action>` | `enable`/`install`, `disable`, `uninstall`, `status`, `start`, `stop`, `restart` |
| `loop status [<job>] [--json]` | Validate every job file, show ownership, enablement, next due time, latest results; exit 1 on problems |
| `loop ls` | List job definitions |
| `loop next <job-or-schedule> [-n N] [--tz <timezone>]` | Preview upcoming fire times; marks UTC offset changes |
| `loop logs <job> [-n N] [--failed] [--last] [--run <id>] [-f]` | Inspect history or output, or `loop logs daemon` |
| `loop env <job> [--show-values]` | Show shell, working directory, and effective environment |
| `loop add <id> [--every|--cron|--name|--notify] -- <command...>` | Create a job |
| `loop edit <job>` | Edit a validated private copy in `$VISUAL`/`$EDITOR` |
| `loop rm <job> [--purge]` | Remove a job; `--purge` also deletes history |
| `loop import crontab` / `loop import cron.d` | Preview and stage cron migrations |
| `loop skill install [--dir <dir>] [--force]` / `print` | Install the agent skill into `~/.claude/skills` and `~/.agents/skills` |
| `loop completion <bash|zsh|fish>` | Print shell completion |
| `loop version` | Print version and commit |

A target is a job ID (`list-home`), a YAML filename (`list-home.yaml`), or an absolute path to a YAML file in `~/.loop/loops/`. `loop help <command>` shows details. Two files may not declare the same ID.

## Use with AI agents

`loop skill install` teaches Claude Code, Codex, and other coding agents to drive Loop. It writes the embedded `loop-skill` skill to `~/.claude/skills/loop-skill/SKILL.md` and `~/.agents/skills/loop-skill/SKILL.md`; `--dir` installs into one folder. Reinstalling leaves an identical copy alone and refuses to replace a modified one without `--force`. `loop skill print` writes the skill unchanged.

## Examples

[50 example jobs](examples/README.md) cover backups, cleanup, updates, monitoring, reports, development, and personal reminders. Most need a path or URL changed first; each description says what. Copy one into `~/.loop/loops/`, run `loop once <id>`, then enable its schedule.

## Develop and release

```sh
go test -race ./...
go vet ./...
```

Releases are built by GoReleaser from a tag: push `vX.Y.Z` and the release workflow publishes macOS and Linux archives for amd64 and arm64, `SHA256SUMS`, and the Homebrew formula in `mazen160/homebrew-tap` (needs a `HOMEBREW_TAP_GITHUB_TOKEN` secret). Run it locally with `goreleaser release --clean`.

## License

MIT. See [LICENSE](LICENSE).
