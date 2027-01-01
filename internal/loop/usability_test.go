//go:build !windows

package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSuggestCommand(t *testing.T) {
	for typed, want := range map[string]string{"stauts": "status", "enabel": "enable", "lgos": "logs", "xyzzy": ""} {
		if got := suggestCommand(typed); got != want {
			t.Errorf("suggestCommand(%q) = %q, want %q", typed, got, want)
		}
	}
}

func TestShellWordQuotesOnlyWhenNeeded(t *testing.T) {
	for word, want := range map[string]string{"echo": "echo", "~/notes/": "~/notes/", "a b": "'a b'", "$HOME": "'$HOME'", "": "''", "it's": `'it'"'"'s'`} {
		if got := shellWord(word); got != want {
			t.Errorf("shellWord(%q) = %q, want %q", word, got, want)
		}
	}
}

func TestUsabilityShortcutsAndGuards(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if code, out, _ := runCLI(t, "add", "hello", "--", "echo", "hi"); code != 0 || !strings.Contains(out, "loop once hello") {
		t.Fatalf("add: %d %q", code, out)
	}
	body, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".loop", "loops", "hello.yaml"))
	if err != nil || !strings.Contains(string(body), "run: echo hi\n") {
		t.Fatalf("job file: %q %v", body, err)
	}
	if code, _, errOut := runCLI(t, "enable", "hello"); code != 1 || !strings.Contains(errOut, "no schedule to enable") {
		t.Fatalf("enable on-demand job: %d %q", code, errOut)
	}
	if code, _, _ := runCLI(t, "add", "tick", "--every", "every 5 minutes", "--", "true"); code != 0 {
		t.Fatal("add with every prefix failed")
	}
	if code, out, _ := runCLI(t, "enable", "tick"); code != 0 || !strings.Contains(out, "No runner is active") {
		t.Fatalf("enable: %d %q", code, out)
	}
	if _, out, _ := runCLI(t, "status"); !strings.Contains(out, "Every 5 minutes") || !strings.Contains(out, "loop service enable") {
		t.Fatalf("status: %q", out)
	}
	if code, out, _ := runCLI(t, "--version"); code != 0 || !strings.HasPrefix(out, "loop ") {
		t.Fatalf("--version: %d %q", code, out)
	}
	if code, _, errOut := runCLI(t, "stauts"); code != 2 || !strings.Contains(errOut, `Did you mean "status"?`) {
		t.Fatalf("typo: %d %q", code, errOut)
	}
	if _, out, _ := runCLI(t, "logs", "hello"); !strings.Contains(out, "has not run yet") {
		t.Fatalf("logs before a run: %q", out)
	}
	if code, out, _ := runCLI(t, "ls", "--json"); code != 0 || !strings.Contains(out, `"id": "tick"`) || !strings.Contains(out, `"enabled": true`) {
		t.Fatalf("ls --json: %d %q", code, out)
	}
}
