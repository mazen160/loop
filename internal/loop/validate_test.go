//go:build !windows

package loop

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDurationSpellings(t *testing.T) {
	for input, want := range map[string]time.Duration{
		// Period words and bare units.
		"secondly": time.Second, "minutely": time.Minute, "hourly": time.Hour,
		"daily": day, "weekly": week, "monthly": month,
		"sec": time.Second, "second": time.Second, "min": time.Minute, "minute": time.Minute,
		"hour": time.Hour, "day": day, "week": week, "month": month, "Hourly": time.Hour,
		// Amount and unit, singular and plural, with or without a space.
		"30 sec": 30 * time.Second, "30 secs": 30 * time.Second, "45 seconds": 45 * time.Second,
		"1 min": time.Minute, "5 mins": 5 * time.Minute, "10 minutes": 10 * time.Minute,
		"1 hour": time.Hour, "2 hours": 2 * time.Hour, "3 hrs": 3 * time.Hour, "1 hr": time.Hour,
		"1 day": day, "2 days": 2 * day, "1 week": week, "2 weeks": 2 * week,
		"1 month": month, "3 months": 3 * month, "30mins": 30 * time.Minute, "2  hours": 2 * time.Hour,
		"4 w": 4 * week, "2 mo": 2 * month,
		// Go durations still work.
		"90s": 90 * time.Second, "1h30m": 90 * time.Minute,
	} {
		got, err := parseDuration(input)
		if err != nil || got != want {
			t.Errorf("%q: got %v %v, want %v", input, got, err, want)
		}
	}
	for _, input := range []string{"", "0 mins", "-5 mins", "fortnightly", "5 parsecs", "mo", "h", "1.5 hours"} {
		if _, err := parseDuration(input); err == nil {
			t.Errorf("%q: accepted", input)
		}
	}
}

func TestEveryWordsScheduleAndDescribe(t *testing.T) {
	for every, label := range map[string]string{
		"hourly": "Hourly", "daily": "Daily", "weekly": "Weekly", "monthly": "Monthly",
		"minute": "Every minute", "30 mins": "Every 30 mins", "2 Hours": "Every 2 hours",
	} {
		j := job{ID: "x", Name: "x", Run: "true", Every: every}
		spec, err := j.timing(time.UTC, false)
		if err != nil {
			t.Fatalf("%q: %v", every, err)
		}
		if got := spec.describe(j); got != label {
			t.Errorf("%q: described as %q, want %q", every, got, label)
		}
	}
}

func TestStatusValidatesEveryJobFile(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	dir := filepath.Join(a.root, "loops")
	files := map[string]string{
		"good.yaml":         "id: good\nname: good\nevery: hourly\nrun: 'true'\n",
		"typo.yaml":         "id: typo\nname: typo\nevry: daily\nrun: 'true'\n",
		"bad-every.yaml":    "id: bad-every\nname: x\nevery: fortnightly\nrun: 'true'\n",
		"no-shell.yaml":     "id: no-shell\nname: x\nshell: /no/such/shell\nrun: 'true'\n",
		"no-workdir.yaml":   "id: no-workdir\nname: x\nworkdir: ~/missing\nrun: 'true'\n",
		"never.yaml":        "id: never\nname: x\ncron: \"0 0 30 2 *\"\nrun: 'true'\n",
		"copy-of-good.yaml": "id: good\nname: duplicate\nrun: 'true'\n",
	}
	for name, body := range files {
		writeFixture(t, filepath.Join(dir, name), body)
	}
	code, err := a.status("", false)
	if err != nil || code != 1 {
		t.Fatalf("status: %d %v", code, err)
	}
	report := out.String()
	for _, want := range []string{
		`line 3: unknown key "evry"`,
		`bad-every.yaml: every: expected a positive duration`,
		`no-shell.yaml: shell /no/such/shell is not an executable file`,
		`no-workdir.yaml: workdir ` + filepath.Join(a.home, "missing") + ` does not exist`,
		`never.yaml: cron "0 0 30 2 *" never matches`,
		`good.yaml: job ID good is also defined in copy-of-good.yaml`,
		`copy-of-good.yaml: job ID good is also defined in good.yaml`,
		`Checked 7 job files in ` + dir + `: 7 with problems.`,
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report is missing %q:\n%s", want, report)
		}
	}

	// JSON output carries the same counts.
	out.Reset()
	a.status("", true)
	var parsed struct{ Checked, Invalid int }
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil || parsed.Checked != 7 || parsed.Invalid != 7 {
		t.Fatalf("json counts: %+v %v", parsed, err)
	}

	// With the problems fixed, every file is reported valid.
	if strings.Contains(report, "loop.job") {
		t.Errorf("report leaks Go type names:\n%s", report)
	}
	for name := range files {
		if name != "good.yaml" {
			if err := removeIfExists(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	out.Reset()
	if code, err := a.status("", false); code != 0 || err != nil || !strings.Contains(out.String(), "Checked 1 job file in "+dir+": all valid.") {
		t.Fatalf("clean status: %d %v\n%s", code, err, out.String())
	}
}
