//go:build !windows

package loop

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestInstallScriptVerifiesChecksum(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install script targets Unix")
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		t.Skip("install script targets amd64 and arm64")
	}
	tag := "v9.9.9"
	archiveName := fmt.Sprintf("loop_9.9.9_%s_%s.tar.gz", runtime.GOOS, arch)
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho fake loop\n")
	if err := tw.WriteHeader(&tar.Header{Name: "loop", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	checksum := hex.EncodeToString(sum[:])
	goodSums := checksum + "  " + archiveName + "\n"
	var sumsMu sync.Mutex
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": tag})
		case "/" + tag + "/" + archiveName:
			_, _ = w.Write(archive.Bytes())
		case "/" + tag + "/SHA256SUMS":
			sumsMu.Lock()
			body := goodSums
			sumsMu.Unlock()
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(installDir string) *exec.Cmd {
		cmd := exec.Command("sh", script)
		cmd.Env = append(os.Environ(),
			"LOOP_API_URL="+server.URL+"/releases/latest",
			"LOOP_RELEASES_URL="+server.URL,
			"LOOP_INSTALL_DIR="+installDir,
		)
		return cmd
	}
	dir := t.TempDir()
	if out, err := run(dir).CombinedOutput(); err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	installed, err := os.ReadFile(filepath.Join(dir, "loop"))
	if err != nil || string(installed) != string(body) {
		t.Fatalf("installed binary: %q %v", installed, err)
	}

	// A tampered checksum must stop the install before writing anything.
	sumsMu.Lock()
	goodSums = strings.Repeat("0", 64) + "  " + archiveName + "\n"
	sumsMu.Unlock()
	badDir := t.TempDir()
	out, err := run(badDir).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "checksum mismatch") {
		t.Fatalf("tampered download accepted: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(badDir, "loop")); !os.IsNotExist(err) {
		t.Fatal("tampered download was installed")
	}
}
