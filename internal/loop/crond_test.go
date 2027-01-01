//go:build !windows

package loop

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeFiles(t *testing.T, root string, files map[string]string, mode os.FileMode) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportCrontabRefusesSystemFormat(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	a.settings.zone, a.user, a.etc = time.UTC, "alice", t.TempDir()
	path := filepath.Join(t.TempDir(), "exported")
	writeFiles(t, filepath.Dir(path), map[string]string{"exported": "0 */12 * * * root test -x /usr/bin/certbot && certbot -q renew\n" +
		"30 2 * * 1 alice /usr/local/bin/backup.sh\n@daily echo report\n"}, 0o644)
	if err := a.importCrontab(context.Background(), []string{"crontab", "--file", path}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Count(got, "manual review") != 2 || strings.Count(got, "looks like the user field of a system crontab") != 2 {
		t.Fatalf("system lines were not caught:\n%s", got)
	}
	if !regexp.MustCompile(`echo-\w+ +0 0 \* \* \* +@daily echo report`).MatchString(got) {
		t.Fatalf("user line was blocked:\n%s", got)
	}

	writeFiles(t, a.etc, map[string]string{"cron.d/certbot": "0 3 * * * root certbot renew\n", "crontab": ""}, 0o644)
	for _, file := range []string{filepath.Join(a.etc, "cron.d", "certbot"), filepath.Join(a.etc, "crontab")} {
		err := a.importCrontab(context.Background(), []string{"crontab", "--file", file})
		if err == nil || !strings.Contains(err.Error(), "use loop import cron.d") {
			t.Fatalf("%s: %v", file, err)
		}
	}
}

func TestImportCronD(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	a.settings.zone, a.user, a.etc = time.UTC, me.Username, t.TempDir()
	writeFiles(t, a.etc, map[string]string{
		"crontab":                "SHELL=/bin/sh\n17 * * * * root cd / && run-parts --report /etc/cron.hourly\n",
		"cron.d/certbot":         "0 */12 * * * root certbot -q renew\n",
		"cron.d/mine":            "CRON_TZ=Europe/Berlin\nMAILTO=me@example.com\nPATH=/usr/bin:/bin\n30 2 * * 1 " + me.Username + " /usr/local/bin/backup.sh\n",
		"cron.d/other":           "*/5 * * * * " + me.Username + " echo ping\n0 0 * * * " + me.Username + "\n",
		"cron.d/mine.dpkg-old":   "* * * * * root echo stale\n",
		"cron.d/.placeholder":    "",
		"cron.daily/notes.txt":   "not a script\n",
		"anacrontab":             "RANDOM_DELAY=45\n1 5 cron.daily run-parts /etc/cron.daily\n7 0 weekly-report /home/me/bin/report\n@monthly 0 bad\nx 0 bogus echo hi\n",
		"cron.daily/backup-home": "#!/bin/sh\necho backup\n",
	}, 0o644)
	if err := os.Chmod(filepath.Join(a.etc, "cron.daily", "backup-home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.importCronD([]string{"cron.d"}); err != nil {
		t.Fatal(err)
	}
	preview := out.String()
	for _, want := range []string{
		"skip " + filepath.Join(a.etc, "cron.d", ".placeholder") + ": hidden file",
		"skip " + filepath.Join(a.etc, "cron.d", "mine.dpkg-old") + ": package manager leftover",
		"skip " + filepath.Join(a.etc, "cron.daily", "notes.txt") + ": not executable",
		"keep in cron  17 * * * *",
		"keep in cron  0 */12 * * *",
		"runs as root; Loop runs jobs as " + me.Username,
		"keep in cron  every daily  " + filepath.Join(a.etc, "cron.daily", "backup-home"),
		"manual review",
		"expected a schedule, a user and a shell command",
		"unknown anacron period \"x\"",
		"the 5-minute start delay is dropped",
		"RANDOM_DELAY not supported",
		"Preview only.",
	} {
		if !strings.Contains(preview, want) {
			t.Errorf("preview is missing %q", want)
		}
	}
	if t.Failed() {
		t.Fatalf("preview:\n%s", preview)
	}
	if _, err := os.Stat(filepath.Join(a.root, "loops")); !os.IsNotExist(err) {
		t.Fatal("preview wrote job files")
	}

	for range 2 {
		out.Reset()
		if err := a.importCronD([]string{"cron.d", "--write"}); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), "comment out line 4 of "+filepath.Join(a.etc, "cron.d", "mine")) {
		t.Fatalf("write did not say how to retire the source:\n%s", out.String())
	}
	jobs, err := a.catalog()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]job{}
	for _, entry := range jobs {
		byName[entry.job.Name] = entry.job
		if enabled, err := a.files.enabled(entry.job.ID); err != nil || enabled {
			t.Fatalf("%s was staged enabled", entry.job.ID)
		}
	}
	if len(jobs) != 4 {
		t.Fatalf("staged %d jobs: %v", len(jobs), byName)
	}
	backup := byName["backup-sh"]
	if backup.Cron != "30 2 * * 1" || backup.Timezone != "Europe/Berlin" || !backup.Notify || backup.Env["PATH"] != "/usr/bin:/bin" ||
		backup.Run != "/usr/local/bin/backup.sh" || !strings.HasPrefix(backup.ID, "mine-backup-sh-") {
		t.Fatalf("cron.d job: %+v", backup)
	}
	if echo := byName["echo"]; echo.Timezone != "" || echo.Notify || len(echo.Env) != 0 {
		t.Fatalf("settings leaked between cron.d files: %+v", echo)
	}
	if report := byName["weekly-report"]; report.ID != "weekly-report" || report.Every != "weekly" || !report.CatchUp {
		t.Fatalf("anacron job: %+v", report)
	}
	if daily := byName["cron.daily"]; daily.Every != "daily" || daily.Run != "run-parts /etc/cron.daily" {
		t.Fatalf("anacron run-parts job: %+v", daily)
	}

	out.Reset()
	if err := a.importCronD([]string{"cron.d", filepath.Join(a.etc, "cron.daily"), "--run-as-me", "--write", "--job", "daily-backup-home"}); err != nil {
		t.Fatal(err)
	}
	script, err := loadJob(a.root, "daily-backup-home")
	if err != nil {
		t.Fatal(err)
	}
	if script.Every != "daily" || !script.CatchUp || script.Run != shellQuote(filepath.Join(a.etc, "cron.daily", "backup-home")) {
		t.Fatalf("run-parts job: %+v", script)
	}
	if !strings.Contains(out.String(), "cron ran it as root; Loop will run it as "+me.Username) {
		t.Fatalf("--run-as-me did not say what changes:\n%s", out.String())
	}
}

// Dialect edges from the documented dialects: a line that restricts both day
// fields keeps cron's either-day rule, CRON_TZ and TZ reset between files, and
// anacron's RANDOM_DELAY and START_HOURS_RANGE are dropped with a note.
func TestCronDialectEdges(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	a.settings.zone, a.user, a.etc = time.UTC, me.Username, t.TempDir()
	writeFiles(t, a.etc, map[string]string{
		"cron.d/a-zone":  "CRON_TZ=Europe/Berlin\n0 9 1 * 1 " + me.Username + " /bin/a\n",
		"cron.d/b-tz":    "TZ=America/New_York\n0 9 * * * " + me.Username + " /bin/b\n",
		"cron.d/c-plain": "0 9 * * * " + me.Username + " /bin/c\n",
		"anacrontab":     "START_HOURS_RANGE=3-22\nRANDOM_DELAY=30\n1 5 nightly /bin/nightly\n",
	}, 0o644)
	if err := a.importCronD([]string{"cron.d", "--write"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "START_HOURS_RANGE and RANDOM_DELAY not supported, dropped") {
		t.Fatalf("anacron settings were not reported:\n%s", out.String())
	}
	entries, err := a.catalog()
	if err != nil {
		t.Fatal(err)
	}
	byRun := map[string]job{}
	for _, entry := range entries {
		byRun[entry.job.Run] = entry.job
	}
	zoned, tz, plain := byRun["/bin/a"], byRun["/bin/b"], byRun["/bin/c"]
	if zoned.Cron != "0 9 1 * 1" || zoned.Timezone != "Europe/Berlin" || len(zoned.Env) != 0 {
		t.Fatalf("zoned job: %+v", zoned)
	}
	if tz.Timezone != "America/New_York" || tz.Env["TZ"] != "America/New_York" {
		t.Fatalf("TZ job: %+v", tz)
	}
	if plain.Timezone != "" || len(plain.Env) != 0 {
		t.Fatalf("TZ settings leaked into the next file: %+v", plain)
	}
	spec, err := zoned.timing(time.UTC, false)
	if err != nil {
		t.Fatal(err)
	}
	// Both day fields are restricted, so cron matches the 1st OR a Monday.
	// Wednesday 2026-03-04 -> Monday 2026-03-09, before April 1.
	if got := spec.first(time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)).UTC(); got != time.Date(2026, 3, 9, 8, 0, 0, 0, time.UTC) {
		t.Errorf("next after 2026-03-04 = %s, want Monday 2026-03-09 09:00 CET", got)
	}
	// Tuesday 2026-03-31 -> the 1st of April, before Monday April 6.
	if got := spec.first(time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)).UTC(); got != time.Date(2026, 4, 1, 7, 0, 0, 0, time.UTC) {
		t.Errorf("next after 2026-03-31 = %s, want 2026-04-01 09:00 CEST", got)
	}
}

// notify: true is macOS only. Elsewhere runs ignore it so a portable job file
// does not log the same error on every scheduled occurrence.
func TestNotifyIgnoredOffMacOS(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS sends desktop notifications")
	}
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	a.notify = func(context.Context, string, runRecord) error {
		t.Error("desktop notify called off macOS")
		return nil
	}
	a.notifyResult(context.Background(), job{ID: "n", Name: "n", Notify: true, NotifyCondition: "always"}, runRecord{JobID: "n", ExitStatus: 1})
}

func TestImportCronDWithNothingToRead(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	a.etc = t.TempDir()
	if err := a.importCronD([]string{"cron.d"}); err != nil || !strings.Contains(out.String(), "No system cron files") {
		t.Fatalf("%v: %s", err, out.String())
	}
	if err := a.importCronD([]string{"cron.d", "--write"}); err != nil {
		t.Fatal(err)
	}
}

func TestAnacronPeriod(t *testing.T) {
	for period, want := range map[string]string{"1": "daily", "7": "weekly", "3": "3 days", "@monthly": "monthly", "@yearly": "365 days"} {
		got, ok := anacronPeriod(period)
		if !ok || got != want {
			t.Errorf("%s: %q %t", period, got, ok)
		}
		if _, err := parseDuration(got); err != nil {
			t.Errorf("%s: every %q does not parse: %v", period, got, err)
		}
	}
	for _, bad := range []string{"0", "-1", "x", "@reboot"} {
		if _, ok := anacronPeriod(bad); ok {
			t.Errorf("%s was accepted", bad)
		}
	}
}
