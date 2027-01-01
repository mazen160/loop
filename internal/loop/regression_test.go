//go:build !windows

package loop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// enableJobs marks jobs as enabled long ago, as `loop schedule enable` would
// have, without an enable time that clips missed-run windows in tests.
func enableJobs(t *testing.T, a application, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := a.files.updateState(id, func(s *jobState) error {
			enabled := true
			s.Enabled = &enabled
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEditCopyIsNotAJob(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	enableJobs(t, a, "demo")
	dir := filepath.Join(a.root, "loops")
	writeFixture(t, filepath.Join(dir, "demo.yaml"), "id: demo\nname: demo\nevery: 30ms\nrun: echo live\n")
	writeFixture(t, filepath.Join(dir, ".edit-123.yaml"), "id: demo\nname: demo\nevery: 30ms\nrun: echo half-edited\n")
	entries, err := a.catalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].name != "demo.yaml" {
		t.Fatalf("catalog includes hidden files: %+v", entries)
	}
	if _, err := loadJob(a.root, ".edit-123.yaml"); err == nil {
		t.Fatal("loaded a hidden template")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 20*time.Millisecond) }()
	defer func() { cancel(); <-done }()
	outputs := func() []string {
		rows, _ := a.files.history("demo", 50, false, "")
		var out []string
		for _, r := range rows {
			if r.Result == "" { // skip missed and skipped occurrences
				out = append(out, strings.TrimSpace(r.Stdout))
			}
		}
		return out
	}
	waitFor(t, func() bool { return len(outputs()) >= 3 })
	for _, output := range outputs() {
		if output != "live" {
			t.Fatalf("daemon ran %q", output)
		}
	}
	if info, _, err := a.daemonStatus(); err != nil || len(info.Problems) != 0 {
		t.Fatalf("daemon problems: %v %v", info.Problems, err)
	}
}

func TestBackgroundProcessDoesNotHoldRunLock(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "bg", Name: "bg", Run: "sleep 2 >/dev/null 2>&1 &"}
	for range 2 {
		if code, err := a.attempt(context.Background(), j, "once"); code != 0 || err != nil {
			t.Fatalf("run with a background process: %d %v", code, err)
		}
	}
	if held, err := a.files.lockHeld(filepath.Join(a.files.stateDir, "bg.run.lock")); held || err != nil {
		t.Fatalf("run lock held after the job exited: %v %v", held, err)
	}
}

func TestOrphanedCommandKeepsJobBusy(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "orphan", Name: "orphan", Run: "echo fresh"}
	orphan := exec.Command("/bin/sleep", "30")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { orphan.Process.Kill(); orphan.Wait() })
	old := runRecord{JobID: j.ID, RunID: "crashed-run", Trigger: "schedule", StartedAt: time.Now().Add(-time.Minute)}
	if err := a.files.updateState(j.ID, func(s *jobState) error {
		s.Pending, s.PendingPID, s.PendingBoot = &old, orphan.Process.Pid, bootID()
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := a.runAttempt(context.Background(), j, "schedule", true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.attempt(context.Background(), j, "once"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("once while orphan runs: %v", err)
	}
	records := readRecords(t, a.files, j.ID)
	if len(records) != 1 || records[0].Result != "skipped" {
		t.Fatalf("records while orphan runs: %+v", records)
	}

	orphan.Process.Kill()
	orphan.Wait()
	if code, err := a.attempt(context.Background(), j, "once"); code != 0 || err != nil {
		t.Fatalf("run after orphan exited: %d %v", code, err)
	}
	records = readRecords(t, a.files, j.ID)
	if len(records) != 3 || records[1].RunID != old.RunID || records[1].result() != "unknown" || strings.TrimSpace(records[2].Stdout) != "fresh" {
		t.Fatalf("records after orphan exited: %+v", records)
	}
	if state, _ := a.files.state(j.ID); state.Pending != nil || state.PendingPID != 0 {
		t.Fatalf("pending state not cleared: %+v", state)
	}
}

func TestAddCommandStringAndWords(t *testing.T) {
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"echo one && echo two"}, "one\ntwo\n"},
		{[]string{"printf", "%s|", "a b", "it's"}, "a b|it's|"},
	} {
		var out bytes.Buffer
		a := newApplication(t.TempDir(), io.Discard, io.Discard)
		if err := a.addJob(append([]string{"cmd", "--"}, test.args...)); err != nil {
			t.Fatal(err)
		}
		j, err := loadJob(a.root, "cmd")
		if err != nil {
			t.Fatal(err)
		}
		a.stdout = &out
		if code, err := a.attempt(context.Background(), j, "once"); code != 0 || err != nil || out.String() != test.want {
			t.Fatalf("add %q: exit %d, err %v, output %q", test.args, code, err, out.String())
		}
	}
}

func TestLockProbeDoesNotSkipScheduledRun(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "probe", Name: "probe", Run: "echo ok"}
	enableJobs(t, a, j.ID)
	path := filepath.Join(a.files.stateDir, "probe.run.lock")
	created, err := a.files.stateLock(j.ID, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	created.Close()
	probe, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	fd := int(probe.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(20 * time.Millisecond)
		syscall.Flock(fd, syscall.LOCK_UN)
	}()
	_, err = a.runAttempt(context.Background(), j, "schedule", true)
	<-released
	if err != nil {
		t.Fatal(err)
	}
	records := readRecords(t, a.files, j.ID)
	if len(records) != 1 || records[0].result() != "ok" {
		t.Fatalf("scheduled run during a probe: %+v", records)
	}

	held, err := a.files.stateLock(j.ID, "run", false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := a.files.stateLock(j.ID, "run", false); !errors.Is(err, errBusy) {
		t.Fatalf("held lock: %v", err)
	}
}

func TestUntilDueUsesWallClockAndRechecks(t *testing.T) {
	now := time.Now()
	if wait := untilDue(now.Add(time.Hour), now); wait != recheckEvery {
		t.Fatalf("long wait not capped: %v", wait)
	}
	// After sleep the wall clock has passed the due time even though the
	// monotonic clock has not. Strip the monotonic reading to model that.
	due := now.Add(time.Minute)
	if wait := untilDue(due, due.Round(0).Add(time.Second)); wait > 0 {
		t.Fatalf("due run still waiting: %v", wait)
	}
	if wait := untilDue(now.Add(10*time.Second), now); wait != 10*time.Second {
		t.Fatalf("short wait: %v", wait)
	}
}

func TestStatusHealthIgnoresMissedRunsAndNewJobs(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	writeFixture(t, filepath.Join(a.root, "loops", "weekly.yaml"), "id: weekly\nname: weekly\ncron: \"0 9 * * 1\"\nrun: echo ok\n")
	enableJobs(t, a, "weekly")
	runner, err := a.files.stateLock("weekly", "scheduler", false)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	at := time.Now().UTC()
	add := func(r runRecord) {
		r.JobID, r.StartedAt, r.FinishedAt = "weekly", at, at
		if err := a.files.append(r); err != nil {
			t.Fatal(err)
		}
	}
	check := func(stage string, want int) {
		t.Helper()
		if code, err := a.status("", false); code != want || err != nil {
			t.Fatalf("%s: status %d %v, want %d", stage, code, err, want)
		}
	}
	check("no runs yet", 0)
	add(runRecord{Result: "missed", Missed: 2})
	check("only missed", 0)
	add(runRecord{ExitStatus: 1})
	add(runRecord{Result: "skipped"})
	check("failed then skipped", 1)
	add(runRecord{ExitStatus: 1, Interim: true})
	add(runRecord{})
	check("recovered", 0)
	runner.Close()
	check("no runner", 1)
}

func TestEnvironmentKeepsLocaleAndTempDir(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	t.Setenv("LANG", "en_CA.UTF-8")
	t.Setenv("TMPDIR", "/private/user-tmp")
	env, err := a.environment(job{ID: "env"})
	if err != nil {
		t.Fatal(err)
	}
	values := env.values
	if values["LANG"] != "en_CA.UTF-8" || values["TMPDIR"] != "/private/user-tmp" {
		t.Fatalf("inherited: LANG=%q TMPDIR=%q", values["LANG"], values["TMPDIR"])
	}
	t.Setenv("LANG", "")
	t.Setenv("TMPDIR", "")
	env, err = a.environment(job{ID: "env"})
	if err != nil {
		t.Fatal(err)
	}
	values = env.values
	if values["LANG"] != "C.UTF-8" || values["TMPDIR"] != "/tmp" {
		t.Fatalf("defaults: LANG=%q TMPDIR=%q", values["LANG"], values["TMPDIR"])
	}
}

func TestJobFilePermissions(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	path := filepath.Join(a.root, "loops", "perm.yaml")
	writeFixture(t, path, "id: perm\nname: perm\nrun: 'true'\n")
	load := func(mode os.FileMode) error {
		t.Helper()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := loadJob(a.root, "perm")
		return err
	}
	if err := load(0o644); err != nil {
		t.Fatalf("0644: %v", err)
	}
	if err := load(0o646); err == nil || !strings.Contains(err.Error(), "chmod go-w") {
		t.Fatalf("world-writable: %v", err)
	}
	// Group write is accepted only for a user private group, which depends on
	// the account running the test: staff on macOS, often a private group on Linux.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	private := ownerWritable(fakeMode{info, 0o664}, path)
	if err := load(0o664); (err == nil) != private {
		t.Fatalf("group-writable with private group %v: %v", private, err)
	}
}

type fakeMode struct {
	os.FileInfo
	mode os.FileMode
}

func (f fakeMode) Mode() os.FileMode { return f.mode }

func TestDaemonLogsBusyHandOffOnce(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	writeFixture(t, filepath.Join(a.root, "loops", "held.yaml"), "id: held\nname: held\nevery: 1h\nrun: 'true'\n")
	enableJobs(t, a, "held")
	foreground, err := a.files.stateLock("held", "scheduler", false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 15*time.Millisecond) }()
	time.Sleep(400 * time.Millisecond)
	foreground.Close()
	waitFor(t, func() bool { info, _, _ := a.daemonStatus(); return info.Jobs["held"] != "" })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(a.files.logDir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(body), "held by another runner"); count != 1 {
		t.Fatalf("hand-off logged %d times:\n%s", count, body)
	}
}

func TestRetryDelayIsCapped(t *testing.T) {
	delay, base := 30*time.Second, 30*time.Second
	for range 20 {
		delay = nextRetryDelay(delay, base)
	}
	if delay != time.Hour {
		t.Fatalf("default cap: %v", delay)
	}
	if delay := nextRetryDelay(2*time.Hour, 2*time.Hour); delay != 2*time.Hour {
		t.Fatalf("longer configured delay: %v", delay)
	}
	if delay := nextRetryDelay(time.Minute, time.Minute); delay != 2*time.Minute {
		t.Fatalf("doubling: %v", delay)
	}
}

func TestAddWithoutNotifyOmitsCondition(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	if err := a.addJob([]string{"quiet", "--every", "1 hour", "--", "true"}); err != nil {
		t.Fatal(err)
	}
	if err := a.addJob([]string{"loud", "--notify", "always", "--", "true"}); err != nil {
		t.Fatal(err)
	}
	quiet, _ := os.ReadFile(a.jobPath("quiet"))
	loud, _ := os.ReadFile(a.jobPath("loud"))
	if strings.Contains(string(quiet), "notify") || !strings.Contains(string(loud), "notify-condition: always") {
		t.Fatalf("quiet:\n%s\nloud:\n%s", quiet, loud)
	}
}

func TestDaemonLogsIncludeRotatedFile(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	if err := a.logs(context.Background(), "daemon", 20, false, false, false, ""); err != nil || !strings.Contains(out.String(), "No daemon log yet") {
		t.Fatalf("missing log: %v %q", err, out.String())
	}
	out.Reset()
	path := filepath.Join(a.files.logDir, "daemon.log")
	writeFixture(t, path+".1", "old\n")
	writeFixture(t, path, "new\n")
	if err := a.logs(context.Background(), "daemon", 20, false, false, false, ""); err != nil || out.String() != "old\nnew\n" {
		t.Fatalf("rotated log: %v %q", err, out.String())
	}
}
