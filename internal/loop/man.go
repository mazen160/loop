package loop

// manPage is the roff source for loop(1). scripts/gen-assets.sh writes it to
// man/loop.1 for packages.
const manPage = `.TH LOOP 1 "" "loop" "User Commands"
.SH NAME
loop \- YAML scheduled jobs for macOS and Linux without crontab
.SH SYNOPSIS
.B loop
.I command
.RI [ options ]
.RI [ target ]
.br
.B loop
.RB (
run | once )
.I target
.br
.B loop
.RB ( enable | disable )
.I target
.SH DESCRIPTION
Loop runs shell commands on a schedule from readable YAML files in
.IR ~/.loop/loops/ .
Each run records exit status, duration, stdout and stderr. Jobs stay disabled
until enabled, and scheduled jobs only run while a runner is active:
.B loop run
in the foreground or the per-user service from
.BR "loop service enable" .
.SH COMMANDS
.TP
.BI "loop run " target
Run one job's schedule in the foreground. Use
.B \-once
to run immediately instead.
.TP
.BI "loop once " target
Run a job immediately, even when its schedule is disabled, and return the
command's exit status.
.TP
.BR "loop schedule list" ", " "loop enable " target ", " "loop disable " target
List enabled schedules, or set the declarative
.B enabled
field in a job file.
.TP
.BR "loop daemon"
Supervise every enabled job in the foreground. Reloads changed job files every
five seconds, including edits made directly to YAML.
.TP
.BR "loop service " action
Manage the user's launchd (macOS) or systemd (Linux) service:
.BR enable ", " disable ", " status ", " start ", " stop ", " restart ",
.BR install ", " uninstall .
.TP
.BR "loop status [" "\fIjob\fB" "] [" "\\-\\-json" "]"
Validate every job file (including dependency cycles), show runner health,
last results, and next runs. Exits 1 when anything needs attention.
.TP
.BI "loop logs " job " [" "\\-n N" "] [" "\\-\\-failed" "] [" "\\-\\-last" "] [" "\\-\\-run ID" "] [" "\\-f" "]"
Show recent runs, print one run's output, or follow new runs. Use
.B loop logs daemon
for supervisor events.
.TP
.BI "loop next " target " [" "\\-n N" "] [" "\\-\\-tz ZONE" "]"
Preview upcoming run times for a job, cron expression, or
.RI "every " interval .
.TP
.BI "loop env " job " [" "\\-\\-show-values" "]"
Show the effective shell, working directory and environment, with likely
secrets redacted.
.TP
.BI "loop add " id " [options] \\-\\- " command
Create a job file. Options:
.BR \\-\\-every ,
.BR \\-\\-cron ,
.BR \\-\\-name ,
.BR \\-\\-notify .
.TP
.BI "loop edit " job ", " "loop rm " job " [" "\\-\\-purge" "], " "loop ls " [" "\\-\\-json" ]
Edit with validation, remove a job, or list jobs.
.TP
.BR "loop import crontab" " / " "loop import cron.d"
Preview and stage migrations from user or system cron definitions.
.TP
.BR "loop skill " install
Install the embedded agent skill for coding agents.
.TP
.BI "loop completion " shell
Print bash, zsh, fish, or PowerShell completion.
.TP
.BR "loop upgrade [" "\\-\\-check" "] [" "\\-\\-force" "]"
Download the latest GitHub release for this OS and architecture, verify its
SHA-256 checksum against SHA256SUMS, and replace the running binary.
.TP
.BR "loop man"
Print this manual page source.
.TP
.BR "loop version"
Print the version and commit.
.SH JOB FILES
One job per file,
.IR ~/.loop/loops/<id> .yaml ,
with the filename stem matching
.BR id .
Required fields are
.BR id ,
.B name
and
.BR run .
Optional fields:
.BR description ,
.BR every ,
.BR cron ,
.BR timezone ,
.BR workdir ,
.BR shell ,
.BR login\\-shell ,
.BR env ,
.BR timeout ,
.BR retries ,
.BR retry\\-delay ,
.BR catch\\-up ,
.BR on ,
.BR notify ,
.BR notify\\-condition ,
.BR notify\\-command ,
.BR notify\\-webhook ,
.BR notify\\-include\\-output ,
.BR enabled
and
.BR needs .
.PP
.B enabled
is the declarative source of truth for whether a job runs on its schedule.
Jobs without the field fall back to state written by older Loop versions.
Editing
.B enabled
in the YAML is picked up by a running daemon.
.PP
.B needs
lists job IDs that must finish successfully before this job runs. When all
dependencies have succeeded since this job last ran, Loop runs it
automatically. Cycles and unknown dependencies are reported by
.B loop status
and skipped by the daemon.
.PP
.B run\-as
is reserved for future system mode and is rejected by the per-user daemon.
A job waiting between retries keeps its run lock and counts as running.
.SH CONFIGURATION
.B ~/.loop/config.yaml
sets defaults for all jobs:
.BR timezone ,
.BR history\\-retention ,
.BR output\\-retention ,
and
.BR env .
The default timezone is the machine's local timezone. Run summaries are kept
for 90 days and stdout/stderr for one day by default.
.SH ENVIRONMENT
Jobs do not inherit the user's shell. They receive
.BR HOME ,
.BR USER ,
.BR LOGNAME ,
.BR SHELL ,
.BR TMPDIR ,
.BR LANG ,
.B PWD
and a fixed
.BR PATH ;
global and job
.B env
values override them.
.SH WINDOWS
Loop runs natively on Windows amd64 and arm64. The default shell is
.BR cmd.exe ;
set
.B shell:
to
.B powershell.exe
or
.B pwsh
for PowerShell jobs.
.B login\-shell
and
.B run\-as
are rejected. The per-user service is a Task Scheduler logon task named
.IR LoopDaemon
running
.BR "loop daemon --hidden" .
PowerShell completion is printed by
.BR "loop completion powershell" .
.SH ALPINE LINUX
The apk package depends on bash and falls back to
.B /bin/sh
when bash is unavailable. Alpine has no systemd, so
.B loop service
reports that the user service manager is unavailable; run
.B loop daemon
under your own user supervisor instead.
.SH FILES
.TP
.I ~/.loop/loops/*.yaml
Job definitions.
.TP
.I ~/.loop/config.yaml
User defaults.
.TP
.I ~/.loop/logs/<id>.jsonl
Run history, one JSON record per attempt.
.TP
.I ~/.loop/state/
Enablement fallback, schedule cursors and lock files.
.SH SEE ALSO
.BR cron (8),
.BR crontab (1),
.BR systemd.timer (5),
.BR launchd.plist (5)
`
