# Move off cron

> Note: native Windows has no crontab; this importer targets macOS and Linux. On Windows, use Task Scheduler directly until a Task Scheduler importer exists.

Loop imports your crontab and system cron files one job at a time. You can test each job before it takes over and undo the cutover later. For everything else, see the [reference](reference.md).

<img src="images/migrate-from-crontab.svg" alt="loop import crontab previews three entries as Loop jobs, then one is staged, tested, switched over and enabled" width="860">

## Your crontab

Preview is read-only and shows each source line, the proposed job ID and timing, and why anything is blocked or kept in cron.

```sh
loop import crontab                            # preview your crontab
loop import crontab --write --job <id>         # stage one job, disabled
loop once <id>                                 # verify it
loop import crontab --write --disable-source --job <id>   # show the diff, confirm, back up, comment out the entry
loop enable <id>                               # let Loop take over
loop import crontab --restore                  # undo the cutover (checks for intervening edits)
```

`@hourly`/`@daily`/etc. map to five-field cron, `@reboot` is marked for manual review because Loop has no boot trigger yet (login is not equivalent), `SHELL`/`PATH`/`CRON_TZ`/`TZ`/other assignments apply to the lines after them, and `MAILTO` maps to a failure notification (on Linux it is flagged as dropped instead, because desktop notifications are macOS only). Unescaped `%`, system-style user fields, and anything else without a tested equivalent is marked for manual review. Imported jobs get stable IDs, so repeating an import finds the same jobs and reports local edits. Backups are written to `~/.loop/state/crontab.backup.*`.

## System cron files

```sh
loop import cron.d                             # /etc/crontab, /etc/cron.d/*, cron.{hourly,daily,weekly,monthly}/*, /etc/anacrontab
loop import cron.d ~/.anacrontab               # or files and folders you name
loop import cron.d --write --run-as-me         # stage eligible jobs disabled
```

Lines for another user (usually root) stay in cron unless you pass `--run-as-me`. Run-parts scripts become `every: hourly/daily/weekly/monthly` jobs with catch-up on (except hourly). Anacron entries become `every: <period>` jobs with catch-up on; per-entry start delays, `RANDOM_DELAY`, and `START_HOURS_RANGE` are dropped and reported. Loop never edits `/etc`; `--write` tells you which line to comment out or script to remove. Hidden files, editor backups, and package leftovers (`.dpkg-old`, `.rpmnew`) are skipped as cron skips them.
