//go:build !windows

package loop

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"0.1.2", "v0.1.2", 0},
		{"0.1.2", "v0.1.3", -1},
		{"0.2.0", "v0.1.9", 1},
		{"1.0.0", "v1.0.0-rc1", 1},
		{"dev", "v0.1.2", -1},
	} {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestUpgradeVerifiesAndReplacesBinary(t *testing.T) {
	oldVersion := version
	version = "0.1.2"
	t.Cleanup(func() { version = oldVersion })

	archiveName := "loop_0.2.0_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	body := []byte("#!/bin/sh\necho upgraded\n")
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tw := tar.NewWriter(gz)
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
	sum := sha256.Sum256(compressed.Bytes())
	sums := hex.EncodeToString(sum[:]) + "  " + archiveName + "\n"
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.2.0",
				"html_url": server.URL + "/release",
				"assets": []map[string]string{
					{"name": archiveName, "browser_download_url": server.URL + "/" + archiveName},
					{"name": "SHA256SUMS", "browser_download_url": server.URL + "/SHA256SUMS"},
				},
			})
		case "/" + archiveName:
			_, _ = w.Write(compressed.Bytes())
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var out bytes.Buffer
	a := newApplication(t.TempDir(), &out, nil)
	a.releaseAPI = server.URL + "/latest"
	target := filepath.Join(t.TempDir(), "bin", "loop")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.updateTarget = target

	if err := a.upgrade(false, false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(body) {
		t.Fatalf("updated binary: %q %v", got, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("updated binary is not executable: %v %v", info, err)
	}
	if !strings.Contains(out.String(), "Upgraded to v0.2.0") {
		t.Fatalf("upgrade output: %q", out.String())
	}

	// Tampering with the published checksum must leave the binary alone.
	sums = strings.Repeat("0", 64) + "  " + archiveName + "\n"
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.upgrade(false, true); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("bad checksum: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "old" {
		t.Fatalf("failed upgrade replaced the binary: %q", got)
	}
}
