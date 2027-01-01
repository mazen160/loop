//go:build !windows

package loop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFirstRunCreatesDefaultSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".loop")

	if code, _, _ := runCLI(t, "version"); code != 0 {
		t.Fatalf("version exit %d", code)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("version created ~/.loop")
	}

	code, out, errOut := runCLI(t, "once", "list-home")
	if code != 0 || !strings.Contains(errOut, "Created "+root) || !strings.Contains(out, "..") {
		t.Fatalf("first run: exit %d\nstdout %q\nstderr %q", code, out, errOut)
	}
	for _, dir := range []string{"", "loops", "logs", "state"} {
		if info, err := os.Stat(filepath.Join(root, dir)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", dir, info, err)
		}
	}
	if _, err := loadSettings(root); err != nil {
		t.Fatalf("default config.yaml: %v", err)
	}

	if _, _, errOut := runCLI(t, "ls"); strings.Contains(errOut, "Created") {
		t.Fatal("setup ran twice")
	}
	if err := os.Remove(filepath.Join(root, "loops", "list-home.yaml")); err != nil {
		t.Fatal(err)
	}
	runCLI(t, "ls")
	if _, err := os.Stat(filepath.Join(root, "loops", "list-home.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a deleted example job came back")
	}
}

// Every job target the help text shows must exist after first-run setup, so a
// new user can copy any example and have it work.
func TestHelpExamplesWorkAfterSetup(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	if err := a.ensureSetup(); err != nil {
		t.Fatal(err)
	}
	var help bytes.Buffer
	for _, topic := range []string{"", "run", "once", "schedule"} {
		writeHelp(&help, topic)
	}
	targets := 0
	for line := range strings.Lines(help.String()) {
		// Overview rows pad a description column; examples are bare commands.
		if strings.Contains(strings.TrimSpace(line), "  ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "loop" || !slices.Contains([]string{"run", "once", "schedule"}, fields[1]) {
			continue
		}
		target := fields[len(fields)-1]
		if strings.HasPrefix(target, "<") || target == "list" || strings.HasSuffix(target, ">") {
			continue
		}
		targets++
		if _, err := loadJob(a.root, target); err != nil {
			t.Errorf("help example %q: %v", strings.TrimSpace(line), err)
		}
	}
	if targets == 0 {
		t.Fatal("found no example targets in the help text")
	}

	_, err := loadJob(a.root, "sample.yaml")
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "loop ls") {
		t.Fatalf("missing job error: %v", err)
	}
}

func TestSchedulesStayOffUntilEnabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	code, _, errOut := runCLI(t, "run", "list-home")
	if code != 1 || !strings.Contains(errOut, "loop schedule enable list-home") {
		t.Fatalf("run before enable: %d %q", code, errOut)
	}
	if _, out, _ := runCLI(t, "schedule", "list"); out != "No enabled schedules.\n" {
		t.Fatalf("schedule list: %q", out)
	}
	if _, out, _ := runCLI(t, "status", "list-home"); !strings.Contains(out, "disabled") {
		t.Fatalf("status: %q", out)
	}
	if code, out, _ := runCLI(t, "add", "tick", "--every", "1 min", "--", "true"); code != 0 || !strings.Contains(out, "loop enable tick") {
		t.Fatalf("add hint: %d %q", code, out)
	}
	if code, _, _ := runCLI(t, "schedule", "enable", "list-home"); code != 0 {
		t.Fatal("enable failed")
	}
	if _, out, _ := runCLI(t, "schedule", "list"); !strings.Contains(out, "list-home") || strings.Contains(out, "tick") {
		t.Fatalf("after enable: %q", out)
	}

	// The daemon schedules only enabled jobs.
	a := newApplication(home, io.Discard, io.Discard)
	writeFixture(t, filepath.Join(a.root, "loops", "fast.yaml"), "id: fast\nname: fast\nevery: 20ms\nrun: 'true'\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.daemon(ctx, 15*time.Millisecond) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rows, _ := a.files.history("fast", 5, false, ""); len(rows) != 0 {
		t.Fatalf("daemon ran a job that was never enabled: %+v", rows)
	}
}

func TestServiceEnableAndDisable(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			var out bytes.Buffer
			a := newApplication(t.TempDir(), &out, io.Discard)
			s := a.manager(platform, "/opt/loop/bin/loop")
			var calls []string
			loaded, atLogin := false, false
			s.call = func(_ context.Context, name string, args ...string) ([]byte, error) {
				calls = append(calls, name+" "+strings.Join(args, " "))
				if platform == "darwin" {
					switch args[0] {
					case "print":
						if !loaded {
							return []byte("Could not find service"), errors.New("not loaded")
						}
						return []byte("pid = 4321\n"), nil
					case "print-disabled":
						state := "enabled"
						if !atLogin {
							state = "disabled"
						}
						return []byte("disabled services = {\n\t\"loop.daemon\" => " + state + "\n}\n"), nil
					case "enable":
						atLogin = true
					case "disable":
						atLogin = false
					case "bootstrap":
						// launchd refuses to load a service with a disable override.
						if !atLogin {
							return []byte("Bootstrap failed: 5: Input/output error"), errors.New("exit 5")
						}
						loaded = true
					case "bootout":
						loaded = false
					}
					return nil, nil
				}
				switch args[1] {
				case "show":
					if !loaded {
						return []byte("LoadState=not-found\nMainPID=0\n"), nil
					}
					return []byte("LoadState=loaded\nMainPID=4321\n"), nil
				case "is-enabled":
					if !atLogin {
						return []byte("disabled\n"), errors.New("exit 1")
					}
					return []byte("enabled\n"), nil
				case "enable":
					loaded, atLogin = true, true
				case "disable":
					loaded, atLogin = false, false
				}
				return nil, nil
			}
			do := func(action string) string {
				t.Helper()
				out.Reset()
				a.stdin = strings.NewReader("y\n")
				if err := a.service(context.Background(), s, action); err != nil {
					t.Fatalf("%s: %v", action, err)
				}
				return out.String()
			}

			if err := a.service(context.Background(), s, "disable"); err == nil || !strings.Contains(err.Error(), "loop service enable") {
				t.Fatalf("disable before install: %v", err)
			}
			do("enable")
			if !loaded || !atLogin {
				t.Fatalf("after enable: loaded %v, at login %v", loaded, atLogin)
			}
			if status := do("status"); !regexp.MustCompile(`installed +yes\nenabled +yes\nloaded +yes\n`).MatchString(status) {
				t.Fatalf("status after enable: %q", status)
			}
			do("disable")
			if loaded || atLogin {
				t.Fatalf("after disable: loaded %v, at login %v", loaded, atLogin)
			}
			if _, err := os.Stat(s.path); err != nil {
				t.Fatalf("disable removed the service file: %v", err)
			}
			if status := do("status"); !regexp.MustCompile(`installed +yes\nenabled +no\nloaded +no\n`).MatchString(status) {
				t.Fatalf("status after disable: %q", status)
			}
			do("enable") // must clear the disable override before loading again
			if !loaded || !atLogin {
				t.Fatalf("re-enable: loaded %v, at login %v", loaded, atLogin)
			}
			want := "systemctl --user disable --now loop.service"
			if platform == "darwin" {
				want = "launchctl disable " + s.domain + "/loop.daemon"
			}
			if !slices.Contains(calls, want) {
				t.Fatalf("missing %q in %v", want, calls)
			}
		})
	}
}
