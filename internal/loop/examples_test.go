//go:build !windows

package loop

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every file in examples/ must load as a saved job, have a schedule or event,
// and contain shell scripts that bash can parse, so copying one into
// ~/.loop/loops works. The README must list each of them.
func TestExampleJobs(t *testing.T) {
	dir := filepath.Join("..", "..", "examples")
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 50 {
		t.Fatalf("found %d examples, want 50", len(paths))
	}
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		t.Run(strings.TrimSuffix(name, ".yaml"), func(t *testing.T) {
			// Load it exactly as Loop would from ~/.loop/loops.
			a := newApplication(t.TempDir(), nil, nil)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, filepath.Join(a.root, "loops", name), string(body))
			j, err := loadJob(a.root, strings.TrimSuffix(name, ".yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(j.Description) == "" {
				t.Error("missing description")
			}
			spec, err := j.timing(time.UTC, false)
			if err != nil {
				t.Fatal(err)
			}
			if spec.cron != nil && spec.first(time.Now()).IsZero() {
				t.Errorf("cron %q never matches", j.Cron)
			}
			for label, script := range map[string]string{"run": j.Run, "notify-command": j.NotifyCommand} {
				if script == "" {
					continue
				}
				var stderr bytes.Buffer
				check := exec.Command("/bin/bash", "-n", "-c", script)
				check.Stderr = &stderr
				if err := check.Run(); err != nil {
					t.Errorf("%s does not parse: %v %s", label, err, stderr.String())
				}
			}
			if !bytes.Contains(readme, []byte("("+name+")")) {
				t.Errorf("README.md does not link %s", name)
			}
		})
	}
}
