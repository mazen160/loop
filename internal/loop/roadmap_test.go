//go:build !windows

package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestExecutionEnvironmentAndRetry(t *testing.T) {
	var out, stderr bytes.Buffer
	a := newApplication(t.TempDir(), &out, &stderr)
	t.Setenv("LOOP_EXTERNAL_TEST", "do not inherit")
	a.settings = runtimeConfig{env: map[string]string{"VALUE": "default", "FILE": "$HOME/config", "API_TOKEN": "test-token"}}
	writeFixture(t, filepath.Join(a.root, "config.yaml"), "env:\n  VALUE: default\n  FILE: $HOME/config\n  API_TOKEN: test-token\n")
	writeFixture(t, filepath.Join(a.root, "loops", "env.yaml"), "id: env\nname: Environment\nrun: echo ok\n")
	if err := a.printEnvironment("env", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "API_TOKEN=[redacted]") || strings.Contains(out.String(), "test-token") {
		t.Fatal("secret was not redacted")
	}
	out.Reset()

	post := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		select {
		case post <- body:
		default:
			t.Error("duplicate notification")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	j := job{
		ID: "retry", Name: "Retry", Env: map[string]string{"VALUE": "override"},
		Run: `printf '%s\n' "$VALUE" "$FILE" "${LOOP_EXTERNAL_TEST-unset}" "$LOOP_JOB_ID"
if [ ! -e "$HOME/first" ]; then touch "$HOME/first"; exit 7; fi`,
		Retries: 2, RetryDelay: "5ms", NotifyCondition: "success",
		NotifyCommand: `printf '%s:%s' "$LOOP_RESULT" "$LOOP_EXIT_STATUS" > "$HOME/notify"`,
		NotifyWebhook: server.URL,
	}
	code, err := a.attempt(context.Background(), j, "once")
	if err != nil || code != 0 {
		t.Fatalf("execution: %d, %v", code, err)
	}
	history := readRecords(t, a.files, j.ID)
	if len(history) != 2 || history[0].Attempt != 1 || history[0].ExitStatus != 7 || history[1].Attempt != 2 || history[0].RunID == history[1].RunID {
		t.Fatalf("bad retry history: %+v", history)
	}
	if history[1].Stdout != "override\n"+a.home+"/config\nunset\nretry\n" {
		t.Fatalf("environment: %q", history[1].Stdout)
	}
	body, err := os.ReadFile(filepath.Join(a.home, "notify"))
	if err != nil || string(body) != "ok:0" {
		t.Fatalf("notification shell: %q %v", body, err)
	}
	select {
	case payload := <-post:
		if payload["run_id"] != history[1].RunID || payload["stdout"] != nil || payload["result"] != "ok" {
			t.Fatalf("webhook payload: %+v", payload)
		}
	default:
		t.Fatal("webhook not delivered")
	}
}

func TestTimeoutAndCrashRecovery(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "timeout", Run: `trap '' TERM; while :; do sleep 10; done`, Timeout: "50ms"}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	code, err := a.attempt(ctx, j, "once")
	if code != 124 || err != nil || ctx.Err() != nil {
		t.Fatalf("timeout: %d %v (outer %v)", code, err, ctx.Err())
	}
	records := readRecords(t, a.files, j.ID)
	if len(records) != 1 || !records[0].TimedOut || records[0].Interrupted {
		t.Fatalf("timeout records: %+v", records)
	}

	old := runRecord{JobID: "crash", RunID: "old-attempt", Trigger: "schedule", StartedAt: time.Now().Add(-time.Minute)}
	if err := a.files.updateState(old.JobID, func(s *jobState) error { s.Pending = &old; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := a.files.recoverPending(old.JobID); err != nil {
		t.Fatal(err)
	}
	if err := a.files.recoverPending(old.JobID); err != nil {
		t.Fatal(err)
	}
	records = readRecords(t, a.files, old.JobID)
	if len(records) != 1 || records[0].result() != "unknown" || records[0].RunID != old.RunID {
		t.Fatalf("recovery: %+v", records)
	}
}

func TestDaemonReloadPauseAndLocks(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	name := filepath.Join(a.root, "loops", "demo.yaml")
	form := func(run string) string { return "id: demo\nname: demo\nevery: 45ms\nrun: " + run + "\n" }
	writeFixture(t, name, form("echo first"))
	enableJobs(t, a, "demo")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 25*time.Millisecond) }()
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
	seen := func(output string) bool {
		rows, _ := a.files.history("demo", 20, false, "")
		for _, r := range rows {
			if strings.TrimSpace(r.Stdout) == output {
				return true
			}
		}
		return false
	}
	waitFor(t, func() bool { return seen("first") })
	if err := a.daemon(ctx, time.Second); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second daemon: %v", err)
	}
	if err := a.schedule(ctx, job{ID: "demo"}, timing{interval: time.Second}, time.Hour); !errors.Is(err, errBusy) {
		t.Fatalf("foreground lock: %v", err)
	}
	writeFixture(t, name, form("echo second"))
	waitFor(t, func() bool { return seen("second") })
	writeFixture(t, name, "id: demo\ninvalid-key: true\n")
	waitFor(t, func() bool {
		info, _, err := a.daemonStatus()
		return err == nil && strings.Contains(info.Problems["demo.yaml"], "invalid-key")
	})
	if err := a.files.setEnabled("demo", false); err != nil {
		t.Fatal(err)
	}
	lock, err := a.files.stateLock("demo", "run", true)
	if err != nil {
		t.Fatal(err)
	}
	before := len(readRecords(t, a.files, "demo"))
	lock.Close()
	time.Sleep(120 * time.Millisecond)
	if len(readRecords(t, a.files, "demo")) != before {
		t.Error("disabled job continued running")
	}
	writeFixture(t, name, form("echo third"))
	if err := a.files.setEnabled("demo", true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return seen("third") })
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, held, err := a.files.runner("demo"); return err == nil && !held })
}

func TestMissedOccurrencesAndSingleCatchUp(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	start := time.Date(2026, 3, 7, 22, 0, 0, 0, time.UTC)
	spec := timing{interval: time.Hour}
	count, first, last := missedOccurrences(spec, start, start.Add(3*time.Hour))
	if count != 2 || !first.Equal(start.Add(time.Hour)) || !last.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("missed interval: %d %s %s", count, first, last)
	}
	if n, _, _ := missedOccurrences(spec, start, start.Add(-time.Hour)); n != 0 {
		t.Fatal("clock moved backward")
	}
	spring := job{Cron: "30 2 * * *", Timezone: "America/New_York"}
	cron, err := spring.timing(time.UTC, false)
	if err != nil {
		t.Fatal(err)
	}
	due := cron.first(start)
	if due.In(cron.timezone).Day() != 9 || due.In(cron.timezone).Hour() != 2 {
		t.Fatalf("DST gap: %s", due)
	}
	j := job{ID: "missed", Run: "echo catchup", CatchUp: true, Every: "1h"}
	enableJobs(t, a, j.ID)
	ran, err := a.handleGap(context.Background(), j, spec, spec.describe(j), start, start.Add(4*time.Hour), "missed")
	if err != nil || !ran {
		t.Fatalf("catch-up: %t %v", ran, err)
	}
	rows := readRecords(t, a.files, j.ID)
	if len(rows) != 2 || rows[0].Missed != 3 || rows[1].Trigger != "catch-up" {
		t.Fatalf("unexpected catch-up history: %+v", rows)
	}
}

func TestOutputRetentionAndLegacyHistory(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	now := time.Now().UTC()
	for _, r := range []runRecord{
		{JobID: "legacy", StartedAt: now.Add(-91 * 24 * time.Hour), FinishedAt: now.Add(-91 * 24 * time.Hour), Stdout: "too old"},
		{JobID: "legacy", StartedAt: now.Add(-48 * time.Hour), FinishedAt: now.Add(-48 * time.Hour), Stdout: "expired output", ExitStatus: 9},
		{JobID: "legacy", StartedAt: now, FinishedAt: now, Stdout: "recent output"},
	} {
		if err := a.files.append(r); err != nil {
			t.Fatal(err)
		}
	}
	a.prune("legacy")
	rows, err := a.files.history("legacy", 20, false, "")
	if err != nil || len(rows) != 2 || rows[0].Stdout != "recent output" || !rows[1].OutputExpired || rows[1].Stdout != "" || rows[1].id() == "" {
		t.Fatalf("retention: %+v %v", rows, err)
	}
	if err := a.logs(context.Background(), "legacy", 20, false, false, false, rows[1].id()); err != nil || !strings.Contains(out.String(), "Output expired") {
		t.Fatalf("logs: %s %v", out.String(), err)
	}
}

func TestUserServiceWithFakeManagers(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			a := newApplication(t.TempDir(), io.Discard, io.Discard)
			s := a.manager(platform, "/a path/loop")
			var actions []string
			loaded := false
			s.call = func(_ context.Context, name string, args ...string) ([]byte, error) {
				action := strings.Join(args, " ")
				actions = append(actions, name+" "+action)
				if platform == "darwin" {
					switch args[0] {
					case "print":
						if !loaded {
							return []byte("Could not find service"), errors.New("not loaded")
						}
						return []byte("pid = 4321\n"), nil
					case "bootstrap":
						loaded = true
					case "bootout":
						loaded = false
					}
				} else {
					switch args[1] {
					case "show":
						if !loaded {
							return []byte("LoadState=not-found\nMainPID=0\n"), nil
						}
						return []byte("LoadState=loaded\nMainPID=4321\n"), nil
					case "enable":
						loaded = true
					case "disable":
						loaded = false
					}
				}
				return nil, nil
			}
			for _, action := range []string{"install", "install", "status", "uninstall"} {
				a.stdin = strings.NewReader("y\n")
				if err := a.service(context.Background(), s, action); err != nil {
					t.Fatalf("%s: %v", action, err)
				}
				if action == "install" {
					body, err := os.ReadFile(s.path)
					if err != nil || !strings.Contains(string(body), s.binary) {
						t.Fatalf("service file %q %v", body, err)
					}
				}
			}
			if loaded {
				t.Fatal("service is still loaded")
			}
			if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("service file still exists: %v", err)
			}
			want := "systemctl --user enable --now loop.service"
			if platform == "darwin" {
				want = "launchctl bootstrap " + s.domain + " " + s.path
			}
			if !slices.Contains(actions, want) {
				t.Fatalf("missing %q in %v", want, actions)
			}
		})
	}
}

func TestCrontabPreviewCutoverAndRestore(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	a.settings.zone = time.UTC
	original := "PATH=/usr/bin:/bin\nCRON_TZ=UTC\n@daily echo report\n0 8 * * * echo unsafe%input\n"
	current := []byte(original)
	writes := 0
	a.crontab = func(_ context.Context, input []byte) ([]byte, error) {
		if input == nil {
			return bytes.Clone(current), nil
		}
		current = bytes.Clone(input)
		writes++
		return nil, nil
	}
	ctx := context.Background()
	if err := a.importCrontab(ctx, []string{"crontab"}); err != nil {
		t.Fatal(err)
	}
	if writes != 0 || !strings.Contains(out.String(), "manual review") {
		t.Fatalf("preview: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(a.root, "loops")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview created definitions")
	}
	for range 2 {
		if err := a.importCrontab(ctx, []string{"crontab", "--write"}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := a.catalog()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("catalog: %v %v", jobs, err)
	}
	id := jobs[0].job.ID
	if enabled, err := a.files.enabled(id); err != nil || enabled || jobs[0].job.Cron != "0 0 * * *" {
		t.Fatalf("staged job: %+v enabled=%t %v", jobs[0], enabled, err)
	}
	a.stdin = strings.NewReader("y\n")
	if err := a.importCrontab(ctx, []string{"crontab", "--disable-source", "--job", id}); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || !strings.Contains(string(current), "# moved to loop: "+id) || !strings.Contains(string(current), "echo unsafe%input") {
		t.Fatalf("cutover: %s", current)
	}
	after := bytes.Clone(current)
	current = append(current, []byte("# unrelated edit\n")...)
	a.stdin = strings.NewReader("y\n")
	if err := a.importCrontab(ctx, []string{"crontab", "--restore"}); err == nil {
		t.Fatal("restored over a concurrent edit")
	}
	current = after
	if err := a.files.setEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	a.stdin = strings.NewReader("y\n")
	if err := a.importCrontab(ctx, []string{"crontab", "--restore"}); err != nil {
		t.Fatal(err)
	}
	if string(current) != original || writes != 2 {
		t.Fatalf("restore: %s", current)
	}
	if enabled, err := a.files.enabled(id); err != nil || enabled {
		t.Fatal("rollback left Loop enabled in state")
	}
	if enabled, err := a.jobEnabled(mustLoadJob(t, a, id)); err != nil || enabled {
		t.Fatalf("rollback left Loop enabled in YAML: %t %v", enabled, err)
	}
}

func TestTerminalInterruptSignalIsPreserved(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(Signal(syscall.SIGINT))
	if interruptSignal(ctx) != syscall.SIGINT {
		t.Fatal("SIGINT was not preserved")
	}
}

func TestJobCreationEditAndRemoval(t *testing.T) {
	var stdout bytes.Buffer
	a := newApplication(t.TempDir(), &stdout, io.Discard)
	a.settings.zone = time.UTC
	if err := a.addJob([]string{"sample", "--every", "1 hour", "--name", "Sample", "--", "printf", "%s\\n", "hello world"}); err != nil {
		t.Fatal(err)
	}
	if err := a.addJob([]string{"sample", "--", "true"}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite: %v", err)
	}
	ctx := context.Background()
	stdout.Reset()
	if code, err := a.run(ctx, command{action: "once", target: "sample"}); code != 0 || err != nil || stdout.String() != "hello world\n" {
		t.Fatalf("once: %d %v %q", code, err, stdout.String())
	}

	editor := filepath.Join(a.home, "editor")
	writeFixture(t, editor, `#!/bin/sh
if grep -q 'Loop validation:' "$1"; then
  printf 'id: sample\nname: Edited\nrun: echo updated\n' > "$1"
else
  printf 'bad: yaml\n' > "$1"
fi
`)
	if err := os.Chmod(editor, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", shellQuote(editor))
	// The editor shares stdin, as with a terminal. A file keeps exec from
	// copying the answer into the editor before the prompt reads it.
	answer := func(text string) *os.File {
		path := filepath.Join(t.TempDir(), "answer")
		writeFixture(t, path, text)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	a.stdin = answer("n\n")
	if err := a.editJob(ctx, "sample"); err == nil || !strings.Contains(err.Error(), "edit discarded") {
		t.Fatalf("declined reopen: %v", err)
	}
	if job, err := loadJob(a.root, "sample"); err != nil || job.Name != "Sample" {
		t.Fatalf("declined edit changed the definition: %+v %v", job, err)
	}
	a.stdin = answer("y\n")
	if err := a.editJob(ctx, "sample"); err != nil {
		t.Fatal(err)
	}
	job, err := loadJob(a.root, "sample")
	if err != nil || job.Name != "Edited" {
		t.Fatalf("edited definition: %+v %v", job, err)
	}
	if err := a.removeJob("sample", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.jobPath("sample")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("definition still exists")
	}
	if len(readRecords(t, a.files, "sample")) != 1 {
		t.Fatal("removal lost history")
	}
}

func TestResumeDoesNotCatchUpPausedOccurrences(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "paused-gap", Run: "echo replayed", CatchUp: true}
	if err := a.files.setEnabled(j.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := a.files.setEnabled(j.ID, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	spec := timing{interval: time.Hour}
	ran, err := a.handleGap(context.Background(), j, spec, spec.describe(j), now.Add(-4*time.Hour), now, "missed")
	if err != nil || ran || len(readRecords(t, a.files, j.ID)) > 0 {
		t.Fatalf("paused period replayed: %t %v", ran, err)
	}
}
