# Loop reference

Everything Loop reads, writes and runs. For a quick start, see the [README](../README.md).

- [Job files](#job-files)
- [Configuration](#configuration)
- [Environment](#environment)
- [Run history](#run-history)
- [Background service](#background-service)
- [Commands](#commands)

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
enabled: true              # declarative schedule state; falls back to state file if omitted
needs: [mount-backup]      # run after these jobs succeed; cycles are errors
run-as: root               # reserved for system mode; rejected in per-user mode
```

- `id`, `name`, and `run` are required. Unknown keys, invalid IDs, and files whose `id` does not match the filename are rejected. Hidden files are ignored (`loop edit` keeps its copy there).
- **Schedule.** Use `every`, or `cron`, or `on`, or a schedule plus `on`. A one-off job may omit all of them.
  - `every` accepts an amount and unit (`30 secs`, `5 mins`, `2 hours`, `3 days`, `2 weeks`, `1 month`, in singular, plural, or short forms), a bare unit (`minute`, `hour`, `day`), a period word (`hourly`, `daily`, `weekly`, `monthly`), or a Go duration (`90s`, `1h30m`). A month is 30 days; use `cron` for calendar months. Intervals measure elapsed time.
  - `cron` is a five-field expression with the timezone set separately. Preview with `loop next`.
  - `on` lists `login` and `wake` events. `wake` fires after a detected sleep gap. `login` runs once per login, falling back to once per boot.
  - `timezone` is an IANA name such as `America/Vancouver`; used for cron. Otherwise `config.yaml`, then the machine timezone.
- **Execution.** `workdir` (default `$HOME`), `shell` (default `/bin/bash`), `login-shell: true` to run it as a login shell, and `env` for extra variables. `~` and `$HOME` expand in `workdir`, `shell`, and `env` values. `timeout` sends SIGTERM to the process group, waits, then SIGKILL, recording exit status 124. `retries` retries failed or timed attempts (not interrupts) with a delay that doubles each attempt, capped at one hour or `retry-delay`. Each attempt is recorded; notifications fire once on the final result.
- **Enablement.** `enabled: true|false` in the YAML is authoritative when present. `loop enable` / `loop disable` update that field in place (preserving the rest of the file) and mirror it into `~/.loop/state/`. A running daemon rescans job files every 5 seconds, so direct YAML edits — including `enabled` — are picked up without a restart. Disabling then re-enabling via YAML refreshes `EnabledAt`, so the paused period is not replayed as missed occurrences. Jobs without the field keep using the state file. Duplicate job IDs fail the whole catalog: no duplicate is scheduled.
- **Dependencies.** `needs` lists job IDs that must finish successfully before this job runs. A job with `needs` runs automatically after every dependency has a successful latest run that finished since this job last started; it may also have its own `every`/`cron` schedule. Unknown IDs and cycles are reported by `loop status` and skipped by the daemon.
- **Occurrence journal.** Before a scheduled occurrence runs, Loop atomically records both the schedule cursor and an intent. If the process stops between that write and process start, the next daemon or scheduler start records an explicit `unknown` run instead of silently losing the occurrence. Cron lookback is capped at 10,000 occurrences per gap; the cursor moves to the gap end.
- **Retries and overlap.** A job waiting between retries keeps its run lock and counts as running: scheduled triggers are recorded as `skipped`, and `loop once` reports `already running`. `retry-delay` backoff does not release the lock. Disabling or reloading a job stops a pending retry wait, while an already running command is allowed to finish.
- **Version reporting.** Release builds use the tag; `go install ...@vX.Y.Z` builds read the module version from Go build info instead of reporting `dev`. `loop upgrade` detects dpkg/rpm/apk/Homebrew/Nix/Scoop/system-directory ownership, creates a `.backup` beside the binary, restarts the installed service after replacing it, and supports `loop upgrade --rollback`.
- **`run-as`.** System-mode groundwork only: per-user Loop rejects `run-as`; a future explicit system daemon will resolve the target account's home, environment, and credentials before running the child.
- **Missed runs.** Missed occurrences are recorded as `missed`. `catch-up: true` runs at most once after a gap. An attempt interrupted by a crash is recorded as `unknown` and never replayed.
- **Notifications.** `notify: true` shows a desktop notification on macOS; Linux ignores it, so use `notify-command` (for example with `notify-send`). `notify-condition` is `failure` (default), `success`, `change`, or `always`. `notify-command` runs your shell command with `LOOP_JOB_ID`, `LOOP_RESULT`, `LOOP_EXIT_STATUS`, `LOOP_RUN_ID`, and `LOOP_DURATION_MS` (10 second limit). `notify-webhook` POSTs JSON metadata; set `notify-include-output: true` to include stdout and stderr. Notification failures go to stderr and the daemon log and never change the run's status.

## Configuration

`~/.loop/config.yaml` sets defaults for every job:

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

`loop logs <job>` shows the last 20 runs, `--failed` filters failures, `--last` or `--run <id>` prints output (the short ID from the list works), `-f` follows new runs, and `loop logs daemon` reads the supervisor log. The supervisor writes `~/.loop/logs/daemon.log` (1 MiB, one rotation).

## Windows

Loop runs natively on Windows amd64 and arm64:

- **Shells.** The default shell is `cmd.exe` (`cmd.exe /D /S /C <command>`). Set `shell: powershell.exe` or `shell: pwsh` to run a job with `-NoLogo -NoProfile -NonInteractive -Command`. `login-shell` and `run-as` are rejected at validation time.
- **Environment.** Jobs get `HOME` and `USERPROFILE`, `USER` and `USERNAME`, `TMPDIR`, `TEMP`, and `TMP`, plus the fixed PATH rooted at `%SystemRoot%\System32`. `~` and `$HOME` expand to the user profile.
- **Processes.** Timeouts and interrupts terminate the child's Windows Job Object, including descendants. `loop daemon --hidden` hides the console window used by Task Scheduler.
- **Files.** Job files must be owned by the current user (or Administrators when the account is an administrator) and must not grant write access to other users. Symlinks and reparse points are rejected when Loop opens job, log, and state files.
- **Service.** `loop service enable` registers a per-user Task Scheduler task named `LoopDaemon` (logon trigger, `loop.exe daemon --hidden`). `status`, `start`, `stop`, `restart`, `disable`, and `uninstall` map to `schtasks`. System mode is not supported on Windows.
- **Time and events.** Timezone data is embedded (IANA names work). `on: [login]` falls back to once per boot; Windows toast notifications are not implemented, so use `notify-command` or a webhook.
- **Upgrade and install.** Releases are `.zip` archives with `loop.exe`; `scripts/install.ps1` verifies `SHA256SUMS`, and `loop upgrade` replaces the running executable by renaming it to `loop.exe.old` and cleaning up on the next start. PowerShell completion is available with `loop completion powershell`.
- **Cron import.** `loop import crontab` is Unix-oriented; on Windows use Task Scheduler directly until a Task Scheduler importer exists.

## Background service

`loop service enable` installs the user service and starts it at login: a `LaunchAgent` (`~/Library/LaunchAgents/loop.daemon.plist`) on macOS, a user systemd unit (`~/.config/systemd/user/loop.service`) on Linux, or a Task Scheduler task (`LoopDaemon`) on Windows. The unit runs `loop daemon`, which supervises every enabled job, reloads changed definitions every 5 seconds, keeps the last valid version of a job with a bad edit, and shares per-job locks with `loop run` and `loop once`.

On Alpine/OpenRC and minimal containers without a user systemd instance, `loop service` reports that user systemd is unavailable instead of failing silently; run `loop daemon` under your own per-user supervisor. The apk package declares a `bash` dependency and the default shell falls back to `/bin/sh` when bash is absent.

```sh
loop service status          # installed, enabled at login, running
loop service disable         # stop and keep it from starting at login
loop service restart         # start|stop|restart|install|uninstall also exist
```

`loop daemon` runs the same supervisor in the foreground without installing anything. `loop service` prompts before changing anything. On Linux without a user systemd instance, install fails with a message suggesting `loop daemon` under your own supervisor.

## Commands

| Command | Behavior |
| --- | --- |
| `loop once <job>` / `loop run -once <job>` | Run now, write a result, return the child's exit status |
| `loop run <job>` | Run one job's schedule in the foreground |
| `loop schedule list` | List enabled schedules |
| `loop enable <job>` / `loop disable <job>` | Turn a job's schedule on or off by writing `enabled: true|false` to its YAML (same as `loop schedule enable`/`disable`) |
| `loop daemon` | Supervise all enabled jobs in the foreground |
| `loop service <action>` | `enable`/`install`, `disable`, `uninstall`, `status`, `start`, `stop`, `restart` |
| `loop status [<job>] [--json]` | Validate every job file, show ownership, enablement, next due time, latest results; exit 1 on problems |
| `loop ls [--json]` | List job definitions |
| `loop next <job-or-schedule> [-n N] [--tz <timezone>]` | Preview upcoming fire times; marks UTC offset changes |
| `loop logs <job> [-n N] [--failed] [--last] [--run <run>] [-f]` | Inspect history or output, or `loop logs daemon` |
| `loop env <job> [--show-values]` | Show shell, working directory, and effective environment |
| `loop add <id> [--every|--cron|--name|--notify] -- <command...>` | Create a job |
| `loop edit <job>` | Edit a validated private copy in `$VISUAL`/`$EDITOR` |
| `loop rm <job> [--purge]` | Remove a job; `--purge` also deletes history |
| `loop import crontab` / `loop import cron.d` | Preview and stage cron migrations |
| `loop skill install [--dir <dir>] [--force]` / `print` | Install the agent skill into `~/.claude/skills` and `~/.agents/skills` |
| `loop completion <bash|zsh|fish|powershell>` | Print shell completion |
| `loop upgrade [--check] [--rollback] [--force]` | Download the latest release, verify its SHA-256 against `SHA256SUMS`, back up and replace the binary, and restart the managed service. Refuses package-manager-owned installs unless `--force`; `--rollback` restores the previous binary |
| `loop man` | Print the loop(1) manual page roff source |
| `loop version` | Print version and commit |

A target is a job ID (`list-home`), a YAML filename (`list-home.yaml`), or an absolute path to a YAML file in `~/.loop/loops/`. `loop help <command>` shows details. Two files may not declare the same ID.
