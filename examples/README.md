# Example jobs

Fifty Loop jobs based on what people commonly schedule with cron: backups, cleanup, updates, monitoring, reports, development chores, and personal reminders. Each one is a complete job file that loads as-is. Most need a path, host, or URL changed first. The description in each file says what to change.

## Use one

Copy the file into `~/.loop/loops/`, edit the placeholders, and run it once before enabling its schedule.

```sh
bash -c 'cp examples/disk-space-alert.yaml ~/.loop/loops/'
bash -c 'loop once disk-space-alert'
bash -c 'loop schedule enable disk-space-alert'
bash -c 'loop service enable'
```

`loop status` checks every file in `~/.loop/loops/` and reports problems such as a missing working directory or an unknown key. Jobs never run on a schedule until you enable them.

## Before you enable one

- **Environment.** Jobs do not inherit your shell. They get a fixed `PATH` of `/opt/homebrew/bin` (Apple Silicon), `/usr/local/bin`, `/usr/bin`, and `/bin`. Tools installed elsewhere need a `PATH` entry under `env`, as in [pipx-upgrade](pipx-upgrade.yaml) and [govulncheck](govulncheck.yaml), or `login-shell: true`, as in [npm-audit](npm-audit.yaml). Check with `loop env <job>`.
- **SSH.** Jobs do not see your SSH agent. Jobs that push or deploy over SSH need a key they can use on their own, or `SSH_AUTH_SOCK` under `env`.
- **Secrets.** No example stores a password, token, or private URL. They read them from a file or the tool's own config (`~/.pgpass`, `~/.my.cnf`, restic's password file, rclone's config). Two jobs pass a secret to curl on stdin so it stays out of the process list: [dynamic-dns-update](dynamic-dns-update.yaml) and [sync-calendar-ics](sync-calendar-ics.yaml). Keep it that way.
- **macOS privacy.** Jobs that touch Desktop, Downloads, or Time Machine need the loop binary allowed in System Settings > Privacy & Security.
- **Notifications.** `notify: true` shows a macOS notification and is ignored on Linux, where jobs use `notify-command` with `notify-send` instead, as in [journal-errors](journal-errors.yaml).
- **Schedules.** `cron` takes five fields. `every` takes an interval such as `30 mins`, `2 hours`, `hourly`, `daily`, or `weekly`, measured from the last run. `catch-up: true` runs once after the laptop sleeps through a scheduled time.

## Backups

| Job | Schedule | What it does |
| --- | --- | --- |
| [backup-documents](backup-documents.yaml) | 02:00 daily | Mirror ~/Documents to an external drive with rsync, skipping when it is not mounted |
| [backup-postgres](backup-postgres.yaml) | 01:30 daily | One pg_dump file per day, password from ~/.pgpass |
| [backup-mysql](backup-mysql.yaml) | 01:45 daily | Consistent mysqldump without table locks, compressed |
| [backup-sqlite](backup-sqlite.yaml) | hourly | Safe snapshot of a live SQLite database with .backup |
| [backup-dotfiles](backup-dotfiles.yaml) | 21:00 daily | Commit and push dotfiles only when they changed |
| [restic-backup](restic-backup.yaml) | 03:00 daily | Encrypted restic backup of home, caught up after sleep |
| [restic-prune](restic-prune.yaml) | Sunday 05:00 | Apply retention and verify the restic repository |
| [rclone-sync-photos](rclone-sync-photos.yaml) | 04:00 daily | Sync exported photos to cloud storage |
| [brew-bundle-dump](brew-bundle-dump.yaml) | Monday 12:00 | Record installed Homebrew packages in a Brewfile |
| [archive-projects](archive-projects.yaml) | Sunday 05:00 | Weekly tarball of ~/Projects without build folders |

## Cleanup

| Job | Schedule | What it does |
| --- | --- | --- |
| [clean-downloads](clean-downloads.yaml) | 10:00 daily | Delete Downloads older than 30 days and empty folders |
| [clean-tmp](clean-tmp.yaml) | every 6 hours | Expire scratch files in ~/tmp after a week |
| [docker-prune](docker-prune.yaml) | Sunday 03:00 | Remove unused Docker data older than a week |
| [rotate-app-logs](rotate-app-logs.yaml) | 00:15 daily | Compress rotated logs and delete them after 30 days |
| [prune-old-backups](prune-old-backups.yaml) | 06:00 daily | Keep the 14 newest database dumps |
| [clean-xcode-derived-data](clean-xcode-derived-data.yaml) | Friday 13:00 | Remove stale Xcode build folders (macOS) |
| [brew-cleanup](brew-cleanup.yaml) | weekly | Remove old Homebrew versions and downloads |
| [archive-screenshots](archive-screenshots.yaml) | Friday 18:00 | Move week-old screenshots off the Desktop (macOS) |

## Updates and maintenance

| Job | Schedule | What it does |
| --- | --- | --- |
| [brew-outdated](brew-outdated.yaml) | Monday 09:00 | List outdated Homebrew packages without upgrading |
| [apt-upgradable](apt-upgradable.yaml) | 09:00 daily | List pending apt upgrades without root (Debian, Ubuntu) |
| [git-fetch-all](git-fetch-all.yaml) | every 30 mins | Fetch every repository under ~/Projects |
| [git-gc-monthly](git-gc-monthly.yaml) | 1st of the month | Garbage-collect local repositories |
| [acme-renew](acme-renew.yaml) | 03:17 and 15:17 | Renew TLS certificates with acme.sh |
| [pipx-upgrade](pipx-upgrade.yaml) | weekly | Upgrade Python command-line tools |
| [geoip-update](geoip-update.yaml) | Wednesday and Saturday | Refresh MaxMind GeoLite2 databases |

## Monitoring and networking

| Job | Schedule | What it does |
| --- | --- | --- |
| [site-uptime](site-uptime.yaml) | every 5 mins | Check a health endpoint and notify on down and recovery |
| [cert-expiry](cert-expiry.yaml) | 08:00 daily | Fail when a TLS certificate expires within 14 days |
| [internet-check](internet-check.yaml) | every 5 mins | Record when the internet connection drops |
| [dynamic-dns-update](dynamic-dns-update.yaml) | every 5 mins | Keep a Duck DNS hostname pointed at this network |
| [heartbeat-ping](heartbeat-ping.yaml) | 04:00 daily | Run a script, then ping a dead man's switch |
| [restart-if-down](restart-if-down.yaml) | every 2 mins | Restart a small server that stopped |
| [journal-errors](journal-errors.yaml) | hourly at :05 | Report error logs from user services (Linux) |
| [time-machine-age](time-machine-age.yaml) | daily | Alert when Time Machine is more than two days behind (macOS) |
| [docker-unhealthy](docker-unhealthy.yaml) | every 5 mins | Alert on containers failing their health check |
| [disk-space-alert](disk-space-alert.yaml) | every 30 mins | Alert when the home volume is 90 percent full |

## Data and reports

| Job | Schedule | What it does |
| --- | --- | --- |
| [exchange-rates](exchange-rates.yaml) | weekdays 17:00 Berlin | Save the ECB's daily exchange rates as JSON |
| [github-repo-stats](github-repo-stats.yaml) | daily | Append a repository's stars and issues to a CSV |
| [db-csv-export](db-csv-export.yaml) | weekdays 07:00 | Export a reporting query to CSV |
| [git-standup](git-standup.yaml) | weekdays 08:30 | Draft stand-up notes from your recent commits |
| [weekly-report](weekly-report.yaml) | Friday 16:00 | Run your report script and notify when it is ready |
| [sync-calendar-ics](sync-calendar-ics.yaml) | every 30 mins | Mirror a private calendar feed |

## Development

| Job | Schedule | What it does |
| --- | --- | --- |
| [nightly-tests](nightly-tests.yaml) | weeknights 01:00 | Run the full test suite against the latest main |
| [npm-audit](npm-audit.yaml) | Monday 09:00 | Fail on high or critical npm vulnerabilities |
| [govulncheck](govulncheck.yaml) | Monday 09:00 | Scan a Go module for reachable vulnerabilities |
| [warm-cache](warm-cache.yaml) | every 15 mins | Request sitemap pages so the cache stays warm |
| [rebuild-site](rebuild-site.yaml) | hourly | Rebuild a Hugo site and deploy it with rsync |

## Personal

| Job | Schedule | What it does |
| --- | --- | --- |
| [daily-journal](daily-journal.yaml) | 06:00 daily | Create today's journal note from a template |
| [standup-reminder](standup-reminder.yaml) | weekdays 09:55 | Notification before stand-up (macOS) |
| [stretch-reminder](stretch-reminder.yaml) | weekdays, hourly at :50 | Break reminder during work hours (macOS) |
| [sync-notes-on-wake](sync-notes-on-wake.yaml) | every 30 mins, login, wake | Pull and push a Git-backed notes folder |
