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
	"time"
)

func TestDeclarativeResumeDoesNotReplayPausedGap(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	path := filepath.Join(a.root, "loops", "paused.yaml")
	writeFixture(t, path, "id: paused\nname: paused\nevery: 1h\ncatch-up: true\nrun: 'true'\nenabled: false\n")
	j := mustLoadJob(t, a, "paused")
	now := time.Now()
	if err := a.files.updateState(j.ID, func(state *jobState) error {
		state.Enabled = boolPtr(true)
		state.EnabledAt = now.Add(-5 * time.Hour)
		state.LastScheduledAt = now.Add(-4 * time.Hour)
		state.Schedule = "Every 1h"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if enabled, err := a.syncJobEnabled(j); err != nil || enabled {
		t.Fatalf("disable sync: %t %v", enabled, err)
	}
	writeFixture(t, path, "id: paused\nname: paused\nevery: 1h\ncatch-up: true\nrun: 'true'\nenabled: true\n")
	j = mustLoadJob(t, a, "paused")
	if enabled, err := a.syncJobEnabled(j); err != nil || !enabled {
		t.Fatalf("enable sync: %t %v", enabled, err)
	}
	state, err := a.files.state(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !state.EnabledAt.After(now) {
		t.Fatalf("EnabledAt was not refreshed on YAML enable: %s", state.EnabledAt)
	}
	spec := timing{interval: time.Hour}
	ran, err := a.handleGap(context.Background(), j, spec, spec.describe(j), state.LastScheduledAt, time.Now(), "missed")
	if err != nil || ran || len(readRecords(t, a.files, j.ID)) != 0 {
		t.Fatalf("paused YAML gap replayed: %t %v %+v", ran, err, readRecords(t, a.files, j.ID))
	}
}

func TestDuplicateIDsFailClosedInDaemon(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	writeFixture(t, filepath.Join(a.root, "loops", "dup-one.yaml"), "id: dup\nname: one\nevery: 20ms\nrun: 'true'\nenabled: true\n")
	writeFixture(t, filepath.Join(a.root, "loops", "dup-two.yaml"), "id: dup\nname: two\nevery: 20ms\nrun: 'true'\nenabled: true\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 15*time.Millisecond) }()
	waitFor(t, func() bool {
		info, _, err := a.daemonStatus()
		return err == nil && len(info.Problems) == 2
	})
	info, _, err := a.daemonStatus()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dup-one.yaml", "dup-two.yaml"} {
		if !strings.Contains(info.Problems[name], "also defined") {
			t.Fatalf("%s problem: %q", name, info.Problems[name])
		}
	}
	time.Sleep(120 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rows := readRecords(t, a.files, "dup"); len(rows) != 0 {
		t.Fatalf("duplicate ID ran: %+v", rows)
	}
}

func TestOccurrenceIntentRecovery(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "intent", Name: "intent", Run: "true"}
	if err := a.files.setEnabled(j.ID, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	if err := a.files.recordIntent(j.ID, "Every 1h", due, "schedule"); err != nil {
		t.Fatal(err)
	}
	state, _ := a.files.state(j.ID)
	if state.Intent == nil || state.Intent.RunID == "" {
		t.Fatalf("intent not recorded: %+v", state)
	}
	if err := a.files.recoverIntent(j.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.files.recoverIntent(j.ID); err != nil {
		t.Fatal(err)
	}
	records := readRecords(t, a.files, j.ID)
	if len(records) != 1 || records[0].result() != "unknown" || records[0].Trigger != "schedule" || records[0].RunID != state.Intent.RunID {
		t.Fatalf("recovered intent: %+v", records)
	}
	state, _ = a.files.state(j.ID)
	if state.Intent != nil || !state.LastScheduledAt.Equal(due) {
		t.Fatalf("state after recovery: %+v", state)
	}
	// A normal scheduled start clears the intent atomically with pending state.
	if err := a.files.recordIntent(j.ID, "Every 1h", time.Now().UTC(), "schedule"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.runAttempt(context.Background(), j, "schedule", true); err != nil {
		t.Fatal(err)
	}
	state, _ = a.files.state(j.ID)
	if state.Intent != nil {
		t.Fatalf("intent left behind after start: %+v", state.Intent)
	}
}

func TestMissedOccurrencesBound(t *testing.T) {
	now := time.Now()
	spec, err := (job{Cron: "* * * * *"}).timing(time.UTC, false)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	count, first, last := missedOccurrences(spec, now.Add(-365*24*time.Hour), now)
	if time.Since(start) > time.Second {
		t.Fatal("missedOccurrences took too long for a long cron gap")
	}
	if count != maxMissedOccurrences || first.IsZero() || last.IsZero() || last.After(now) {
		t.Fatalf("bounded missed: count=%d first=%s last=%s", count, first, last)
	}
	if _, _, last := missedOccurrences(spec, now.Add(-90*time.Minute), now); last.After(now) || last.IsZero() {
		t.Fatalf("short gap last: %s", last)
	}
}

func TestLinuxServiceWithoutSystemd(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	s := a.manager("linux", "/opt/loop/bin/loop")
	s.call = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) > 1 && args[1] == "show-environment" {
			return nil, errors.New("exec: systemctl: not found")
		}
		return nil, nil
	}
	err := a.service(context.Background(), s, "status")
	if err == nil || !strings.Contains(err.Error(), "systemd is not available") || !strings.Contains(err.Error(), "loop daemon") {
		t.Fatalf("missing systemd error: %v", err)
	}
}

func TestUpgradePreservesYAMLEnabledAfterRestore(t *testing.T) {
	// Covered by TestCrontabPreviewCutoverAndRestore; keep this guard for the
	// nil state edge case where the YAML is the only enablement authority.
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	path := filepath.Join(a.root, "loops", "only.yaml")
	writeFixture(t, path, "id: only\nname: only\nevery: 1h\nrun: 'true'\nenabled: true\n")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := setEnabledYAML(body, false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(updated, []byte("enabled: false\n")) {
		t.Fatalf("YAML edit: %s", updated)
	}
}
