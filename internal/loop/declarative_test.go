//go:build !windows

package loop

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeclarativeEnabledAndDaemonPickup(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	path := filepath.Join(a.root, "loops", "pick.yaml")
	writeFixture(t, path, "id: pick\nname: pick\nevery: 25ms\nrun: 'true'\nenabled: true\n")

	// The YAML field alone enables the job; no state file is required.
	if enabled, err := a.jobEnabled(mustLoadJob(t, a, "pick")); err != nil || !enabled {
		t.Fatalf("enabled from YAML: %t %v", enabled, err)
	}
	if _, err := os.Stat(a.files.statePath("pick")); !os.IsNotExist(err) {
		t.Fatalf("state file should not be needed for YAML enablement: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 20*time.Millisecond) }()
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
	waitFor(t, func() bool { return len(readRecords(t, a.files, "pick")) > 0 })

	// Editing enabled: false in YAML stops the running worker.
	writeFixture(t, path, "id: pick\nname: pick\nevery: 25ms\nrun: 'true'\nenabled: false\n")
	waitFor(t, func() bool {
		lock, err := a.files.stateLock("pick", "scheduler", false)
		if err == nil {
			lock.Close()
			return true
		}
		return false
	})
	afterDisable := len(readRecords(t, a.files, "pick"))
	time.Sleep(120 * time.Millisecond)
	if got := len(readRecords(t, a.files, "pick")); got > afterDisable+1 {
		t.Fatalf("disabled job kept running: %d -> %d", afterDisable, got)
	}

	// Turning it back on in YAML is picked up without a restart.
	writeFixture(t, path, "id: pick\nname: pick\nevery: 25ms\nrun: 'true'\nenabled: true\n")
	waitFor(t, func() bool { return len(readRecords(t, a.files, "pick")) >= afterDisable+2 })
}

func TestEnableWritesDeclarativeField(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	path := filepath.Join(a.root, "loops", "decl.yaml")
	writeFixture(t, path, "# keep this comment\nid: decl\nname: decl\nevery: 1 hour\nrun: 'true'\n")
	ctx := context.Background()
	if _, err := a.run(ctx, command{action: "enable", target: "decl"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "enabled: true\n") || !strings.Contains(string(body), "# keep this comment") {
		t.Fatalf("enable did not update YAML in place:\n%s", body)
	}
	if _, err := a.run(ctx, command{action: "disable", target: "decl"}); err != nil {
		t.Fatal(err)
	}
	body, _ = os.ReadFile(path)
	if !strings.Contains(string(body), "enabled: false\n") || strings.Contains(string(body), "enabled: true") {
		t.Fatalf("disable did not update YAML in place:\n%s", body)
	}
}

func mustLoadJob(t *testing.T, a application, target string) job {
	t.Helper()
	j, err := loadJob(a.root, target)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestDependencyChainAndCycles(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	order := filepath.Join(a.home, "order")
	writeFixture(t, filepath.Join(a.root, "loops", "a.yaml"),
		"id: a\nname: a\nevery: 25ms\nrun: 'printf a >> \"$HOME/order\"'\nenabled: true\n")
	writeFixture(t, filepath.Join(a.root, "loops", "b.yaml"),
		"id: b\nname: b\nneeds: [a]\nrun: 'printf b >> \"$HOME/order\"'\nenabled: true\n")
	writeFixture(t, filepath.Join(a.root, "loops", "c.yaml"),
		"id: c\nname: c\nneeds: [b]\nrun: 'printf c >> \"$HOME/order\"'\nenabled: true\n")
	if entries, err := a.catalog(); err != nil || len(dependencyErrors(entries)) != 0 {
		t.Fatalf("valid chain flagged: %v %v", entries, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 20*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitFor(t, func() bool {
		body, _ := os.ReadFile(order)
		a, b, c := strings.Index(string(body), "a"), strings.Index(string(body), "b"), strings.Index(string(body), "c")
		return a >= 0 && b > a && c > b
	})

	var statusOut bytes.Buffer
	b := newApplication(t.TempDir(), &statusOut, io.Discard)
	writeFixture(t, filepath.Join(b.root, "loops", "x.yaml"), "id: x\nname: x\nneeds: [y]\nrun: 'true'\n")
	writeFixture(t, filepath.Join(b.root, "loops", "y.yaml"), "id: y\nname: y\nneeds: [x]\nrun: 'true'\n")
	entries, err := b.catalog()
	if err != nil {
		t.Fatal(err)
	}
	problems := dependencyErrors(entries)
	if len(problems) != 2 || !strings.Contains(problems["x.yaml"], "dependency cycle") || !strings.Contains(problems["y.yaml"], "dependency cycle") {
		t.Fatalf("cycle problems: %v", problems)
	}
	if code, err := b.status("", false); code == 0 || err != nil || !strings.Contains(statusOut.String(), "dependency cycle") {
		t.Fatalf("status did not flag the cycle: %d %v\n%s", code, err, statusOut.String())
	}
}

func TestManCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	code, out, errOut := runCLI(t, "man")
	if code != 0 || !strings.HasPrefix(out, ".TH LOOP 1") || !strings.Contains(out, "needs") || errOut != "" {
		t.Fatalf("man: %d %q %q", code, out[:min(len(out), 80)], errOut)
	}
	if _, err := os.Stat(filepath.Join(home, ".loop")); !os.IsNotExist(err) {
		t.Fatal("loop man created ~/.loop")
	}
}
