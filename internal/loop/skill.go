package loop

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

//go:embed skill/SKILL.md
var skillContent []byte

const skillName = "loop-skill"

// skillDirs are the user-level skill folders that agents read: Claude Code
// reads ~/.claude/skills, and Codex and other agents read ~/.agents/skills.
func (a application) skillDirs() []string {
	return []string{
		filepath.Join(a.home, ".claude", "skills"),
		filepath.Join(a.home, ".agents", "skills"),
	}
}

func (a application) skill(args []string) (int, error) {
	usage := fmt.Errorf("%w: use loop skill install [--dir <skills-dir>] [--force] or loop skill print", errUsage)
	if len(args) == 0 {
		return 2, usage
	}
	switch args[0] {
	case "print":
		if len(args) != 1 {
			return 2, usage
		}
		_, err := a.stdout.Write(skillContent)
		return 0, err
	case "install":
		flags := commandFlags("skill install")
		dir := flags.String("dir", "", "install into this skills folder only")
		force := flags.Bool("force", false, "replace a copy with different content")
		rest, err := options(flags, args[1:])
		if err != nil {
			return 2, err
		}
		if len(rest) != 0 {
			return 2, usage
		}
		dirs := a.skillDirs()
		if *dir != "" {
			path, err := filepath.Abs(expandHome(*dir, a.home))
			if err != nil {
				return 1, err
			}
			dirs = []string{path}
		}
		return 0, a.installSkill(dirs, *force)
	}
	return 2, usage
}

// installSkill writes <dir>/loop-skill/SKILL.md in each folder. It checks every
// target first, so a conflict in one folder leaves the others untouched.
func (a application) installSkill(dirs []string, force bool) error {
	var install, current []string
	for _, dir := range dirs {
		path := filepath.Join(dir, skillName, "SKILL.md")
		body, err := os.ReadFile(path)
		switch {
		case err == nil && bytes.Equal(body, skillContent):
			current = append(current, path)
		case err == nil && !force:
			return fmt.Errorf("%s has different content; pass --force to replace it", path)
		case err != nil && !errors.Is(err, os.ErrNotExist):
			return err
		default:
			install = append(install, path)
		}
	}
	for _, path := range current {
		fmt.Fprintln(a.stdout, "Up to date", path)
	}
	for _, path := range install {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := replaceFile(path, func(w io.Writer) error { _, err := w.Write(skillContent); return err }); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o644); err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, "Installed", path)
	}
	return nil
}
