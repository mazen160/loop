//go:build !windows

package loop

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkerRetireCancelsRetryWait(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	path := filepath.Join(a.root, "loops", "retrying.yaml")
	writeFixture(t, path, "id: retrying\nname: retrying\nevery: 20ms\nretries: 3\nretry-delay: 10s\nrun: exit 1\nenabled: true\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 15*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("daemon did not exit")
		}
	})

	waitFor(t, func() bool {
		records := readRecords(t, a.files, "retrying")
		return len(records) > 0 && records[len(records)-1].Interim
	})
	writeFixture(t, path, "id: retrying\nname: retrying\nevery: 20ms\nretries: 3\nretry-delay: 10s\nrun: exit 1\nenabled: false\n")
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, held, err := a.files.runner("retrying")
		if err != nil {
			t.Fatal(err)
		}
		if !held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker stayed in retry backoff after being disabled")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRecoverPendingRequiresBootID(t *testing.T) {
	for _, pendingBoot := range []string{"", "different-boot"} {
		t.Run("boot="+pendingBoot, func(t *testing.T) {
			a := newApplication(t.TempDir(), io.Discard, io.Discard)
			orphan := exec.Command("/bin/sleep", "30")
			if err := orphan.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { orphan.Process.Kill(); orphan.Wait() })
			old := runRecord{JobID: "boot", RunID: "old-run", Trigger: "schedule", StartedAt: time.Now().Add(-time.Minute)}
			if err := a.files.updateState(old.JobID, func(s *jobState) error {
				s.Pending, s.PendingPID, s.PendingBoot = &old, orphan.Process.Pid, pendingBoot
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := a.files.recoverPending(old.JobID); err != nil {
				t.Fatal(err)
			}
			records := readRecords(t, a.files, old.JobID)
			if len(records) != 1 || records[0].result() != "unknown" || records[0].RunID != old.RunID {
				t.Fatalf("recovery: %+v", records)
			}
			if state, err := a.files.state(old.JobID); err != nil || state.Pending != nil || state.PendingPID != 0 {
				t.Fatalf("pending not cleared: %+v %v", state, err)
			}
		})
	}
}

func TestCatchUpOverlapRecordsSkipped(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	writeFixture(t, filepath.Join(a.root, "loops", "catchup.yaml"),
		"id: catchup\nname: catchup\nevery: 1h\ncatch-up: true\nrun: 'true'\nenabled: true\n")
	j := mustLoadJob(t, a, "catchup")
	spec := timing{interval: time.Hour}
	lock, err := a.files.stateLock(j.ID, "run", true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, err = a.handleGap(context.Background(), j, spec, spec.describe(j), now.Add(-4*time.Hour), now, "missed")
	lock.Close()
	if err != nil {
		t.Fatal(err)
	}
	records := readRecords(t, a.files, j.ID)
	if len(records) != 2 || records[0].Result != "missed" || records[1].Result != "skipped" || records[1].Trigger != "catch-up" || !strings.Contains(records[1].Error, "previous run") {
		t.Fatalf("catch-up overlap records: %+v", records)
	}
}

func TestRetryBackoffStillCountsAsRunning(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "retrying-lock", Name: "retrying-lock", Run: "exit 9", Retries: 1, RetryDelay: "300ms"}
	done := make(chan error, 1)
	go func() {
		_, err := a.runAttempt(context.Background(), j, "once", false)
		done <- err
	}()
	waitFor(t, func() bool {
		records := readRecords(t, a.files, j.ID)
		return len(records) == 1 && records[0].Interim
	})
	if _, err := a.runAttempt(context.Background(), j, "schedule", true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.attempt(context.Background(), j, "once"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("once during retry backoff: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("retrying job did not finish")
	}
	records := readRecords(t, a.files, j.ID)
	foundSkipped := false
	for _, r := range records {
		if r.Result == "skipped" && r.Trigger == "schedule" {
			foundSkipped = true
		}
	}
	if !foundSkipped {
		t.Fatalf("overlap during backoff was not recorded skipped: %+v", records)
	}
}

func TestRebootImportIsManualReview(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	a.settings.zone, a.user = time.UTC, "alice"
	path := filepath.Join(t.TempDir(), "crontab")
	writeFixture(t, path, "@reboot /usr/local/bin/start-service\n")
	if err := a.importCrontab(context.Background(), []string{"crontab", "--file", path}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "manual review") || !strings.Contains(got, "no boot trigger") || strings.Contains(got, "on: [login]") {
		t.Fatalf("@reboot preview:\n%s", got)
	}
	out.Reset()
	if err := a.importCrontab(context.Background(), []string{"crontab", "--file", path, "--write"}); err == nil || !strings.Contains(err.Error(), "no eligible imports") {
		t.Fatalf("@reboot --write: %v", err)
	}
}

func TestRunAsRequiresSystemModeAndDropsIdentity(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	if _, err := a.environment(job{ID: "x", RunAs: "nobody"}); err == nil || !strings.Contains(err.Error(), "system mode") {
		t.Fatalf("per-user run-as: %v", err)
	}
	current, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if _, err := user.Lookup(current.Username); err != nil {
		t.Skip(err)
	}
	a.system = true
	e, err := a.environment(job{
		ID: "sys", RunAs: current.Username, Workdir: "~/work",
		Env: map[string]string{"FILE": "$HOME/config"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e.identity.home != current.HomeDir || e.values["HOME"] != current.HomeDir {
		t.Fatalf("home: %q %q", e.identity.home, e.values["HOME"])
	}
	if e.values["TMPDIR"] != "/tmp" || e.values["LANG"] != "C.UTF-8" {
		t.Fatalf("inherited daemon env: %q %q", e.values["TMPDIR"], e.values["LANG"])
	}
	if e.dir != filepath.Join(current.HomeDir, "work") || e.values["PWD"] != e.dir {
		t.Fatalf("workdir/PWD: %q %q", e.dir, e.values["PWD"])
	}
	if e.values["FILE"] != filepath.Join(current.HomeDir, "config") {
		t.Fatalf("~ expansion: %q", e.values["FILE"])
	}
	cred := e.sysProcAttr().Credential
	if cred == nil || cred.Uid == 0 && current.Uid != "0" || cred.Gid == 0 && current.Gid != "0" {
		t.Fatalf("credential: %+v", cred)
	}
	if !e.sysProcAttr().Setpgid {
		t.Fatal("expected a separate process group")
	}
	if _, err := a.environment(job{ID: "sys", RunAs: "definitely-no-such-loop-user"}); err == nil || !strings.Contains(err.Error(), "run-as") {
		t.Fatalf("unknown run-as: %v", err)
	}
}
