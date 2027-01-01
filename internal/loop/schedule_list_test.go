//go:build !windows

package loop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListEnabledSchedules(t *testing.T) {
	var stdout bytes.Buffer
	a := newApplication(t.TempDir(), &stdout, io.Discard)
	ctx := context.Background()
	list := command{action: "list"}
	if _, err := a.run(ctx, list); err != nil || stdout.String() != "No enabled schedules.\n" {
		t.Fatalf("empty home: output %q, error %v", stdout.String(), err)
	}

	dir := filepath.Join(a.root, "loops")
	for _, fixture := range []struct{ filename, id, schedule string }{
		{"default.yaml", "default", "every: 30 mins\n"},
		{"off.yaml", "off", "every: 1 hour\n"},
		{"manual.yaml", "manual", ""},
		{"nightly.yml", "night-check", "cron: '0 21 * * *'\n"},
	} {
		writeFixture(t, filepath.Join(dir, fixture.filename),
			"id: "+fixture.id+"\nname: Example\nrun: exit 12\n"+fixture.schedule)
	}
	writeFixture(t, filepath.Join(a.root, "config.yaml"), "timezone: UTC\n")
	if _, err := a.run(ctx, command{action: "disable", target: "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(ctx, command{action: "enable", target: "nightly.yml"}); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	if _, err := a.run(ctx, list); err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(stdout.String())
	// "default" was never enabled, so it does not run on a schedule.
	want := strings.Fields("JOB SCHEDULE night-check (\"nightly.yml\") Cron 0 21 * * * (UTC)")
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("enabled schedules:\n%s", stdout.String())
	}
	if _, err := os.Stat(a.files.logDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("listing touched the log directory: %v", err)
	}

	writeFixture(t, filepath.Join(dir, "broken.yaml"), "id: broken\ninvalid-field: true\n")
	stdout.Reset()
	if _, err := a.run(ctx, list); err == nil || !strings.Contains(err.Error(), "broken.yaml") {
		t.Fatalf("expected error identifying the broken definition, got %v", err)
	}
	if !strings.Contains(stdout.String(), "night-check") {
		t.Fatalf("valid schedules missing from partial list:\n%s", stdout.String())
	}
}
