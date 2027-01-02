<div align="center">

# Loop

**Cron jobs you can see, test, and trust.**

Loop runs your shell jobs on a schedule on macOS, Linux, and Windows without crontab.<br>
Every job is a readable YAML file, every run is recorded, and nothing runs until you say so.

[![Release](https://img.shields.io/github/v/release/mazen160/loop?sort=semver)](https://github.com/mazen160/loop/releases)
[![CI](https://github.com/mazen160/loop/actions/workflows/ci.yml/badge.svg)](https://github.com/mazen160/loop/actions/workflows/ci.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/mazen160/loop)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-informational)](#install)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

[Install](#install) · [Quickstart](#quickstart) · [Job files](#job-files) · [Move off cron](docs/migrate-from-cron.md) · [Reference](docs/reference.md) · [Examples](examples/README.md)

<img src="docs/images/overview.svg" alt="loop status shows each job's schedule, state, last result and next run; loop logs shows a failed run's stderr" width="860">

</div>

## Why Loop

Crontab runs your jobs in an environment that isn't your shell, throws their output away, and fails silently. You find out a backup stopped weeks ago when you need it.

Loop is the same idea with the blind spots removed:

- **See it.** `loop status` shows every job, whether it's running, how its last run went, and when it runs next.
- **Test it.** `loop once <job>` runs a job in exactly the environment the scheduler uses, so a job that passes by hand passes on schedule.
- **Trust it.** Every run's exit status, duration, stdout and stderr is kept. Timeouts, retries, catch-up after sleep and failure notifications are built in.

<img src="docs/images/silent-failure.svg" alt="loop status shows a failed nightly backup; loop logs --last shows its exit code and stderr" width="860">

## Install

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/mazen160/loop/main/scripts/install.sh | sh
```

Windows (PowerShell):

```powershell
powershell -ExecutionPolicy Bypass -c "irm https://raw.githubusercontent.com/mazen160/loop/main/scripts/install.ps1 | iex"
```

The installers download the release archive for your OS and architecture, verify it against `SHA256SUMS`, and install `loop` to `~/.local/bin` or `/usr/local/bin` (Unix) / `%LOCALAPPDATA%\Programs\loop` (Windows). Set `LOOP_VERSION`, `LOOP_INSTALL_DIR`, or `LOOP_RELEASES_URL` to override defaults. On Windows, Loop uses `cmd.exe` by default; set `shell: powershell.exe` or `shell: pwsh` for PowerShell jobs. `login-shell` and `run-as` are rejected on Windows.

Other options:

```sh
go install github.com/mazen160/loop/cmd/loop@latest  # Go 1.26+
loop upgrade --check                                # see if a newer release exists
loop upgrade                                        # verify, back up, replace, and restart the service
loop upgrade --rollback                             # restore the previous binary
```

Prebuilt archives for macOS, Linux, and Windows (amd64 and arm64), plus deb, rpm and apk packages with a man page and shell completions, are on the [releases page](https://github.com/mazen160/loop/releases). To build from a checkout, run `go build -o bin/loop ./cmd/loop`; `loop man` prints the manual page source.

## Quickstart

```sh
loop add hello --every "1 min" -- echo hello     # create a job (disabled)
loop once hello                                  # test it now
loop logs hello --last                           # read its stdout and stderr
loop enable hello                                # turn on its schedule
loop service enable                              # run enabled jobs in the background, at every login
loop status                                      # check on everything
```

The first run creates `~/.loop/` with a commented `config.yaml` and a starter job, `list-home`. New jobs stay disabled until you enable their schedule, and jobs only run while a runner is active: `loop service` in the background or `loop run <job>` in the foreground. `loop status` tells you which.

> [!TIP]
> Want to see it without touching your setup? `bash scripts/demo.sh` runs the quickstart in a throwaway home directory.

<img src="docs/images/test-then-schedule.svg" alt="loop add creates a job, loop once runs it and reports ok, loop enable turns on its schedule, loop next lists the next three runs" width="860">

## Job files

Each job is one file, `~/.loop/loops/<id>.yaml`:

```yaml
id: backup-notes
name: Back up notes
run: rsync -a ~/notes/ /Volumes/backup/notes/
every: 1 hour            # or cron: "0 9 * * 1-5", or on: [login, wake]
timeout: 15 mins
retries: 2
catch-up: true           # run once after the laptop sleeps through a slot
notify-condition: failure
enabled: true           # or run: loop enable backup-notes
needs: [mount-backup]   # run after these jobs succeed (cycle-checked)
```

Only `id`, `name` and `run` are required. `enabled` in the YAML is the source of truth once present; a running daemon picks up edits to it within seconds. `needs` chains jobs so a dependent runs after every listed job has succeeded since its own last run; cycles and unknown IDs are reported by `loop status`. Edit files directly or with `loop edit <job>`, which validates before saving. `loop status` checks every file and points at the problem. The [reference](docs/reference.md#job-files) lists every field.

<img src="docs/images/laptop-slept.svg" alt="loop logs shows two runs missed during sleep, a catch-up run that failed, and a retry that succeeded" width="860">

## Features

| | |
| --- | --- |
| **Schedules** | Plain intervals (`every: 30 mins`, `daily`), five-field `cron` with a timezone, `login` / `wake` triggers, and `needs:` dependency chains with cycle detection. `loop next` previews upcoming runs. |
| **Reliable runs** | Timeouts that kill the whole process group, retries with backoff, catch-up after sleep, and one run at a time per job. |
| **History** | A JSONL record per run with result, exit status, duration and up to 64 KiB of stdout and stderr. `loop logs -f` follows live. |
| **Predictable environment** | A fixed, inspectable environment instead of your shell profile. `loop env <job>` shows exactly what a job gets, with secrets redacted. |
| **Notifications** | macOS desktop alerts, any shell command, or a JSON webhook, on failure, success, change or every run. |
| **Background service** | A per-user launchd agent, systemd user unit, or Windows Task Scheduler logon task. No root needed and no system files changed. |
| **Cron migration** | Preview your crontab or `/etc/cron.d`, import one job at a time, and undo the cutover. [Guide](docs/migrate-from-cron.md). |
| **Agent-friendly** | `loop skill install` teaches Claude Code, Codex and other coding agents to manage jobs for you. |

## Move off cron

`loop import crontab` previews how each crontab entry would become a Loop job. Stage one, test it, switch it over, and undo with `--restore` if you need to. See the [migration guide](docs/migrate-from-cron.md).

<img src="docs/images/migrate-from-crontab.svg" alt="loop import crontab previews three entries as Loop jobs, then one is staged, tested, switched over and enabled" width="860">

## How it compares

| | cron | systemd timers / launchd | Loop |
| --- | --- | --- | --- |
| Job definition | One line in a shared table | A unit or plist per job | One YAML file per job |
| Test a job as it will run | No | Partly (`systemctl start`, `launchctl kickstart`) | `loop once` |
| Run history and output | Mail, if configured | journald on Linux, files you set up on macOS | Built in, per run |
| Catch-up after sleep | No (needs anacron) | `Persistent=` / launchd coalescing | `catch-up: true` |
| Retries and timeouts | Hand-written | Partly | Built in |
| Works the same on macOS, Linux, and Windows | Mostly | No | Yes (desktop alerts are macOS only) |

The OS schedulers do more: system-wide jobs, resource limits, socket activation. If you need those, use them. Loop is for the jobs you would otherwise put in your own crontab.

## Examples

[50 ready-made jobs](examples/README.md) cover backups, cleanup, updates, monitoring, reports, development chores and reminders. Copy one into `~/.loop/loops/`, change the path or URL its description mentions, run `loop once <id>`, then enable it.

## Documentation

- [Reference](docs/reference.md): job fields, configuration, environment, run history, the background service and every command.
- [Move off cron](docs/migrate-from-cron.md): import crontab and system cron files one job at a time.
- `loop help <command>`: details for any command, in your terminal.

## Contributing

Bug reports and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for setup and conventions, and [SECURITY.md](SECURITY.md) to report a vulnerability privately.

## License

The project is licensed under the [MIT License](LICENSE).

## Author

**Mazin Ahmed**

- Website: [https://mazinahmed.net](https://mazinahmed.net)
- Email: mazin [at] mazinahmed [dot] net
- Twitter: [https://twitter.com/mazen160](https://twitter.com/mazen160)
- LinkedIn: [http://linkedin.com/in/infosecmazinahmed](http://linkedin.com/in/infosecmazinahmed)
- GitHub: [https://github.com/mazen160](https://github.com/mazen160)
