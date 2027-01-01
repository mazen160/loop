//go:build !windows

package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadJob(t *testing.T) {
	root := t.TempDir()
	saved := filepath.Join(root, "loops", "example.yaml")
	body := "id: example\nname: Example\nrun: echo hello\nevery: 30 mins\n"
	writeFixture(t, saved, body)
	j, err := loadJob(root, "example")
	if err != nil || j.Run != "echo hello" || j.NotifyCondition != "failure" {
		t.Fatalf("load saved job: %+v, %v", j, err)
	}

	template := filepath.Join(root, "loops", "template.yml")
	writeFixture(t, template, body)
	for _, target := range []string{"template.yml", template} {
		j, err = loadJob(root, target)
		if err != nil || j.ID != "example" {
			t.Fatalf("load template %q: %+v, %v", target, j, err)
		}
	}

	outside := filepath.Join(t.TempDir(), "outside.yaml")
	writeFixture(t, outside, body)
	if _, err := loadJob(root, outside); err == nil || !strings.Contains(err.Error(), "~/.loop/loops") {
		t.Fatalf("expected a home-only template error, got %v", err)
	}
	if _, err := loadJob(root, "./template.yml"); err == nil {
		t.Fatal("template resolved relative to the invocation directory")
	}
	if err := os.Symlink(outside, filepath.Join(root, "loops", "link.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadJob(root, "link.yaml"); err == nil {
		t.Fatal("template symlink escaped the Loop home directory")
	}

	for _, tc := range []struct {
		name, target, body, want string
	}{
		{"mismatched filename", "example", strings.Replace(body, "id: example", "id: different", 1), "match the filename"},
		{"unsafe ID", template, strings.Replace(body, "id: example", "id: ../different", 1), "id must"},
		{"unknown key", template, body + "extra: true\n", `unknown key "extra"`},
		{"multiple documents", template, body + "---\nid: extra\n", "single YAML document"},
		{"unknown notification condition", template, body + "notify-condition: maybe\n", "notify-condition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.target
			if path == "example" {
				path = saved
			}
			writeFixture(t, path, tc.body)
			if _, err := loadJob(root, tc.target); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestTimingAndHomeDefaults(t *testing.T) {
	root := t.TempDir()
	retention, zone, err := loadConfig(root)
	if err != nil || retention != 24*time.Hour || zone != time.Local {
		t.Fatalf("defaults: %s, %v, %v", retention, zone, err)
	}
	writeFixture(t, filepath.Join(root, "config.yaml"), "logs-retention: 2 days\ntimezone: America/Vancouver\n")
	retention, zone, err = loadConfig(root)
	if err != nil || retention != 48*time.Hour || zone.String() != "America/Vancouver" {
		t.Fatalf("workspace: %s, %v, %v", retention, zone, err)
	}

	now := time.Date(2026, 12, 28, 15, 45, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		job  job
		next time.Time
	}{
		{"home timezone", job{Cron: "0 9 * * *"}, time.Date(2026, 12, 28, 9, 0, 0, 0, zone)},
		{"job timezone", job{Cron: "0 9 * * *", Timezone: "Europe/Berlin"}, time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)},
		{"immediate interval", job{Every: "30 mins"}, now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timing, err := tc.job.timing(zone, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := timing.first(now); !got.Equal(tc.next) {
				t.Fatalf("next %s, want %s", got, tc.next)
			}
		})
	}
	interval := timing{interval: 30 * time.Minute}
	if got := interval.next(now, now.Add(65*time.Minute)); !got.Equal(now.Add(90 * time.Minute)) {
		t.Fatalf("interval caught up to a missed run: %s", got)
	}
	for _, invalid := range []job{
		{},
		{Every: "0"},
		{Every: "1000000000000000000 days"},
		{Every: "30 mins", Cron: "* * * * *"},
		{Cron: "*/15 * * * * *"},
		{Cron: "70 * * * *"},
		{Cron: "* * * * *", Timezone: "Invalid/Zone"},
	} {
		if _, err := invalid.timing(zone, false); err == nil {
			t.Errorf("accepted invalid schedule %+v", invalid)
		}
	}
	if _, err := (job{}).timing(zone, true); err != nil {
		t.Fatalf("one-off without a schedule: %v", err)
	}
}
