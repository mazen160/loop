//go:build windows

package loop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWindowsLockContention(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	first, err := a.files.stateLock("job", "run", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.files.stateLock("job", "run", false); !errors.Is(err, errBusy) {
		t.Fatalf("second lock: %v", err)
	}
	if held, err := a.files.lockHeld(first.Name()); err != nil || !held {
		t.Fatalf("lockHeld while held: %t %v", held, err)
	}
	first.Close()
	second, err := a.files.stateLock("job", "run", false)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	second.Close()
}

func TestWindowsSetupAndLoadJob(t *testing.T) {
	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, io.Discard)
	if err := a.ensureSetup(); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSettings(a.root); err != nil {
		t.Fatalf("default config rejected: %v", err)
	}
	if _, err := loadJob(a.root, "list-home"); err != nil {
		t.Fatalf("starter job rejected: %v", err)
	}
}

func TestWindowsEnvironmentAndValidation(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	e, err := a.environment(job{ID: "env"})
	if err != nil {
		t.Fatal(err)
	}
	if e.shell != "cmd.exe" {
		t.Fatalf("default shell: %q", e.shell)
	}
	if e.values["HOME"] != a.home || e.values["USERPROFILE"] != a.home {
		t.Fatalf("home env: %+v", e.values)
	}
	if !strings.Contains(strings.ToLower(e.values["PATH"]), "system32") {
		t.Fatalf("PATH: %q", e.values["PATH"])
	}
	if _, err := e.shellPath(); err != nil {
		t.Fatalf("cmd.exe not found on PATH: %v", err)
	}
	for name, j := range map[string]job{
		"login shell": {ID: "x", Name: "x", Run: "echo hi", LoginShell: true},
		"run-as":      {ID: "x", Name: "x", Run: "echo hi", RunAs: "nobody"},
	} {
		if err := j.validateFields(); err == nil {
			t.Errorf("%s accepted on Windows", name)
		}
	}
}

func TestWindowsProcessTreeTimeout(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	j := job{ID: "timeout", Name: "timeout", Run: "ping -n 10 127.0.0.1 > NUL", Timeout: "200ms"}
	start := time.Now()
	code, err := a.attempt(context.Background(), j, "once")
	if code != 124 || err != nil {
		t.Fatalf("timeout: %d %v", code, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("timed-out job was not terminated promptly")
	}
	records, err := a.files.history(j.ID, 5, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || !records[0].TimedOut {
		t.Fatalf("records: %+v", records)
	}
}

func TestWindowsOwnerWritableAndReparse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "job.yaml")
	if err := os.WriteFile(path, []byte("id: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ownerWritable(info, path) {
		t.Fatal("fresh user-owned file was rejected")
	}
	link := filepath.Join(dir, "link.yaml")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if _, err := openNoFollow(link, os.O_RDONLY, 0); err == nil {
		t.Fatal("openNoFollow followed a symlink")
	}
}

func TestWindowsServiceTaskXMLAndActions(t *testing.T) {
	a := newApplication(t.TempDir(), io.Discard, io.Discard)
	s := a.manager("windows", `C:\Program Files\Loop\loop.exe`)
	xml := s.unit()
	for _, want := range []string{"<Task version=\"1.2\"", "<LogonTrigger>", "daemon --hidden", `C:\Program Files\Loop\loop.exe`, "IgnoreNew", "PT0S"} {
		if !strings.Contains(xml, want) {
			t.Fatalf("task XML missing %q:\n%s", want, xml)
		}
	}
	var calls []string
	s.call = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	if err := a.installService(context.Background(), s, false, nil); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(s.path); err != nil || !strings.Contains(string(body), "daemon --hidden") {
		t.Fatalf("task file: %q %v", body, err)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "schtasks /Create /TN LoopDaemon /XML") || !strings.Contains(calls[1], "schtasks /Run /TN LoopDaemon") {
		t.Fatalf("install calls: %v", calls)
	}
	for _, action := range []string{"disable", "start", "stop", "restart"} {
		if err := a.windowsServiceAction(context.Background(), s, action); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if err := a.windowsServiceAction(context.Background(), s, "uninstall"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("task file left behind: %v", err)
	}
}

func TestWindowsInstallZip(t *testing.T) {
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	w, err := zw.Create("loop.exe")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("fake windows binary")
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "loop.exe")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installZip(archive.Bytes(), target); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(body) {
		t.Fatalf("replaced binary: %q %v", got, err)
	}
}

func TestWindowsPowerShellInstaller(t *testing.T) {
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		shell, err = exec.LookPath("powershell")
		if err != nil {
			t.Skip("PowerShell not available")
		}
	}
	tag := "v9.9.9"
	archiveName := "loop_9.9.9_windows_" + runtime.GOARCH + ".zip"
	body := []byte("fake loop windows exe")
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	w, err := zw.Create("loop.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	sums := hex.EncodeToString(sum[:]) + "  " + archiveName + "\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": tag})
		case "/" + tag + "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/" + tag + "/" + archiveName:
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(dir string) ([]byte, error) {
		cmd := exec.Command(shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script)
		cmd.Env = append(os.Environ(),
			"LOOP_API_URL="+server.URL+"/releases/latest",
			"LOOP_RELEASES_URL="+server.URL,
			"LOOP_INSTALL_DIR="+dir,
		)
		return cmd.CombinedOutput()
	}
	installDir := t.TempDir()
	if out, err := run(installDir); err != nil {
		t.Fatalf("installer failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(installDir, "loop.exe"))
	if err != nil || string(got) != string(body) {
		t.Fatalf("installed exe: %q %v", got, err)
	}
}
