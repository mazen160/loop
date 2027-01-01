//go:build !windows

package loop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestSkillPrintIsEmbeddedFile(t *testing.T) {
	code, out, _ := runCLI(t, "skill", "print")
	source, err := os.ReadFile(filepath.Join("skill", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || out != string(source) {
		t.Fatalf("print: exit %d, output differs from skill/SKILL.md", code)
	}
	if !strings.HasPrefix(out, "---\nname: loop-skill\ndescription: ") {
		t.Fatalf("frontmatter: %q", out[:min(len(out), 60)])
	}
}

func TestSkillInstallClaudeAndAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	claude := filepath.Join(home, ".claude", "skills", "loop-skill", "SKILL.md")
	agents := filepath.Join(home, ".agents", "skills", "loop-skill", "SKILL.md")

	code, out, errOut := runCLI(t, "skill", "install")
	if code != 0 || !strings.Contains(out, "Installed "+claude) || !strings.Contains(out, "Installed "+agents) {
		t.Fatalf("install: %d %q %q", code, out, errOut)
	}
	for _, path := range []string{claude, agents} {
		body, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(body, skillContent) {
			t.Fatalf("%s: %v", path, err)
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
			t.Fatalf("%s mode %v", path, info.Mode().Perm())
		}
	}

	if code, out, _ := runCLI(t, "skill", "install"); code != 0 || strings.Count(out, "Up to date") != 2 {
		t.Fatalf("reinstall: %d %q", code, out)
	}

	writeFixture(t, claude, "local changes\n")
	code, _, errOut = runCLI(t, "skill", "install")
	if code == 0 || !strings.Contains(errOut, "--force") {
		t.Fatalf("modified copy: %d %q", code, errOut)
	}
	if body, _ := os.ReadFile(claude); string(body) != "local changes\n" {
		t.Fatal("conflict overwrote the modified copy")
	}
	if code, _, errOut := runCLI(t, "skill", "install", "--force"); code != 0 {
		t.Fatalf("force: %d %q", code, errOut)
	}
	if body, _ := os.ReadFile(claude); !bytes.Equal(body, skillContent) {
		t.Fatal("force did not replace the modified copy")
	}
}

func TestSkillInstallIntoOneDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	t.Chdir(project)
	if code, _, errOut := runCLI(t, "skill", "install", "--dir", ".claude/skills"); code != 0 {
		t.Fatalf("relative dir: %d %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(project, ".claude", "skills", "loop-skill", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "skill", "install", "--dir", "~/.agents/skills"); code != 0 {
		t.Fatalf("home dir: %d %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "loop-skill", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatal("--dir also installed into the default folders")
	}
	if code, _, _ := runCLI(t, "skill", "remove"); code != 2 {
		t.Fatalf("unknown action exit %d", code)
	}
}

// Every loop command the skill teaches must exist, so the skill cannot drift
// from the CLI.
func TestSkillMentionsOnlyRealCommands(t *testing.T) {
	known := map[string]bool{"run": true, "once": true, "schedule": true, "help": true}
	for _, word := range regexp.MustCompile(`\bloop ([a-z]+)`).FindAllStringSubmatch(string(skillContent), -1) {
		if !known[word[1]] && !roadmapCommand(word[1]) {
			t.Errorf("SKILL.md mentions unknown command loop %s", word[1])
		}
	}
	if len(skillContent) == 0 {
		t.Fatal("empty skill")
	}
}
