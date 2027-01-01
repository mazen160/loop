//go:build !windows

package loop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func readRecords(t *testing.T, f files, id string) []runRecord {
	t.Helper()
	lock, err := f.logLock(id)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	log, err := os.Open(f.logPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	var records []runRecord
	decoder := json.NewDecoder(bufio.NewReader(log))
	for {
		var record runRecord
		if err := decoder.Decode(&record); errors.Is(err, io.EOF) {
			return records
		} else if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
}

func TestRunOnceUsesHomeAndLogsBeforeNotify(t *testing.T) {
	var stdout, stderr bytes.Buffer
	a := newApplication(t.TempDir(), &stdout, &stderr)
	workspace := t.TempDir()
	t.Chdir(workspace)
	writeFixture(t, filepath.Join(workspace, "loop", "config.yaml"), "unknown-option: true\n")
	template := filepath.Join(a.root, "loops", "example.yaml")
	writeFixture(t, template, `id: example
name: Example
run: |
  printf 'running from %s\n' "$PWD"
  printf 'command failed\n' >&2
  exit 7
notify: true
`)

	notified := false
	a.notify = func(_ context.Context, name string, record runRecord) error {
		notified = true
		records := readRecords(t, a.files, record.JobID)
		if name != "Example" || len(records) != 1 || records[0].ExitStatus != 7 {
			t.Errorf("notification preceded the saved record: %q, %+v", name, records)
		}
		return errors.New("notifier unavailable")
	}
	wantNotify := runtime.GOOS == "darwin" // notify: true is macOS only

	ctx := context.Background()
	if _, err := a.run(ctx, command{action: "disable", target: "example"}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	code, err := a.run(ctx, command{action: "once", target: "example.yaml"})
	if code != 7 || err != nil || notified != wantNotify {
		t.Fatalf("once returned status %d, %v, notified=%t", code, err, notified)
	}
	records := readRecords(t, a.files, "example")
	wantOut := "running from " + a.home + "\n"
	if len(records) != 1 || records[0].Trigger != "once" || records[0].Stdout != wantOut || records[0].Stderr != "command failed\n" {
		t.Fatalf("unexpected records: %+v", records)
	}
	if _, err := os.Stat(filepath.Join(a.home, ".loop", "logs", "example.jsonl")); err != nil {
		t.Fatalf("missing home log: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "loop", "logs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace logs should be ignored, stat returned %v", err)
	}
	wantStderr := "command failed\n"
	if wantNotify {
		wantStderr += "loop: notify example: notifier unavailable\n"
	}
	if stdout.String() != wantOut || stderr.String() != wantStderr {
		t.Fatalf("stdout=%q, stderr=%q", stdout.String(), stderr.String())
	}
}

type readyOutput chan struct{}

func (ready readyOutput) Write(p []byte) (int, error) {
	select {
	case ready <- struct{}{}:
	default:
	}
	return len(p), nil
}

func TestInterruptAndOverlappingRun(t *testing.T) {
	ready := make(readyOutput, 1)
	a := newApplication(t.TempDir(), ready, io.Discard)
	j := job{ID: "wait", Run: "trap 'exit 19' TERM; printf ready; while :; do sleep 1; done"}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(Signal(syscall.SIGTERM))
	done := make(chan error, 1)

	go func() {
		code, err := a.attempt(ctx, j, "once")
		if err == nil && code != 19 {
			err = fmt.Errorf("exit status %d, want 19 from the SIGTERM handler", code)
		}
		done <- err
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("job never started")
	}
	if _, err := a.attempt(ctx, j, "once"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("overlapping one-off attempt: %v", err)
	}
	if code, err := a.attempt(ctx, j, "schedule"); code != 0 || err != nil {
		t.Fatalf("scheduled overlap returned %d, %v", code, err)
	}

	cancel(Signal(syscall.SIGTERM))
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted job did not finish")
	}
	records := readRecords(t, a.files, j.ID)
	if len(records) != 1 || !records[0].Interrupted || records[0].ExitStatus != 19 {
		t.Fatalf("unexpected interrupted history: %+v", records)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition was not met before the deadline")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestForegroundScheduleControls(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "repeat", Run: "exit 7"}
	if err := a.files.setEnabled(j.ID, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	spec := timing{interval: 25 * time.Millisecond}
	go func() { done <- a.schedule(ctx, j, spec, time.Hour) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("scheduler did not stop")
		}
	})

	waitFor(t, func() bool {
		lock, err := a.files.stateLock(j.ID, "scheduler", false)
		if err == nil {
			lock.Close()
			return false
		}
		if !errors.Is(err, errBusy) {
			t.Fatal(err)
		}
		return true
	})
	if err := a.schedule(ctx, j, spec, time.Hour); err == nil {
		t.Fatal("started a second scheduler")
	}
	if err := a.files.setEnabled(j.ID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(readRecords(t, a.files, j.ID)) >= 2 })

	if err := a.files.setEnabled(j.ID, false); err != nil {
		t.Fatal(err)
	}
	lock, err := a.files.stateLock(j.ID, "run", true)
	if err != nil {
		t.Fatal(err)
	}
	count := len(readRecords(t, a.files, j.ID))
	lock.Close()
	time.Sleep(3 * spec.interval)
	if got := len(readRecords(t, a.files, j.ID)); got != count {
		t.Fatalf("disabled schedule ran again: %d records, want %d", got, count)
	}

	if err := a.files.setEnabled(j.ID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(readRecords(t, a.files, j.ID)) > count })
}

func TestRetentionPreservesConcurrentAppendsAndRepairsPartialTail(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	now := time.Now().UTC()
	id := "retention"
	if err := a.files.append(runRecord{JobID: id, FinishedAt: now.Add(-25 * time.Hour), Stdout: "expired"}); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(a.files.logPath(id), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.WriteString("{\"unfinished\":"); err != nil {
		log.Close()
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := a.files.append(runRecord{JobID: id, FinishedAt: now}); err != nil {
				t.Error(err)
			}
		})
	}
	if err := a.files.prune(id, now.Add(-24*time.Hour)); err != nil {
		t.Error(err)
	}
	wg.Wait()

	records := readRecords(t, a.files, id)
	if len(records) != 8 {
		t.Fatalf("prune left %d records, want 8", len(records))
	}
	for _, record := range records {
		if !record.FinishedAt.Equal(now) {
			t.Errorf("prune kept expired record: %+v", record)
		}
	}
	mode, err := os.Stat(a.files.logPath(id))
	if err != nil {
		t.Fatal(err)
	}
	if mode.Mode().Perm() != 0o600 {
		t.Errorf("log mode %o, want 600", mode.Mode().Perm())
	}
}
