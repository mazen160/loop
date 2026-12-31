package loop

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var homeVariable = regexp.MustCompile(`\$\{HOME\}|\$HOME($|[^A-Za-z0-9_])`)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateEnv(vars map[string]string) error {
	for name, value := range vars {
		if !envName.MatchString(name) || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid environment entry %q", name)
		}
	}
	return nil
}

func expandHome(value, directory string) string {
	if value == "~" || strings.HasPrefix(value, "~/") {
		value = directory + value[1:]
	}
	return homeVariable.ReplaceAllStringFunc(value, func(match string) string {
		if strings.HasPrefix(match, "${") {
			return directory
		}
		return directory + strings.TrimPrefix(match, "$HOME")
	})
}

type jobEnvironment struct {
	dir, shell string
	values     map[string]string
}

func (a application) environment(j job) jobEnvironment {
	path := "/usr/local/bin:/usr/bin:/bin"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		path = "/opt/homebrew/bin:" + path
	}
	username := ""
	if account, err := user.Current(); err == nil {
		username = account.Username
	}
	shell := j.Shell
	if shell == "" {
		shell = "/bin/bash"
	}
	shell = expandHome(shell, a.home)
	dir := expandHome(j.Workdir, a.home)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(a.home, dir)
	}
	// Keep the user's locale and per-user temp directory (macOS gives each user
	// a private one). The service may start without LANG, so default to UTF-8.
	lang := os.Getenv("LANG")
	if lang == "" {
		lang = "C.UTF-8"
	}
	values := map[string]string{
		"HOME": a.home, "USER": username, "LOGNAME": username,
		"SHELL": shell, "TMPDIR": os.TempDir(), "LANG": lang, "PATH": path, "PWD": dir,
	}
	for _, source := range []map[string]string{a.settings.env, j.Env} {
		for name, value := range source {
			values[name] = expandHome(value, a.home)
		}
	}
	return jobEnvironment{dir, shell, values}
}

func envStrings(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for i, key := range keys {
		keys[i] = key + "=" + values[key]
	}
	return keys
}

func (e jobEnvironment) shellPath() (string, error) {
	if filepath.IsAbs(e.shell) {
		return e.shell, nil
	}
	if strings.ContainsRune(e.shell, filepath.Separator) {
		return filepath.Join(e.dir, e.shell), nil
	}
	for _, directory := range filepath.SplitList(e.values["PATH"]) {
		if !filepath.IsAbs(directory) {
			directory = filepath.Join(e.dir, directory)
		}
		path := filepath.Join(directory, e.shell)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", fmt.Errorf("shell %q not found on job PATH", e.shell)
}

func (a application) printEnvironment(target string, show bool) error {
	j, err := loadJob(a.root, target)
	if err != nil {
		return err
	}
	e := a.environment(j)
	shell, err := e.shellPath()
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "shell %s\nworkdir %s\nlogin-shell %t\n", shell, e.dir, j.LoginShell)
	if !show {
		for name := range e.values {
			for _, part := range []string{"TOKEN", "SECRET", "KEY", "PASSWORD", "CREDENTIAL"} {
				if strings.Contains(strings.ToUpper(name), part) {
					e.values[name] = "[redacted]"
					break
				}
			}
		}
	}
	_, err = fmt.Fprintln(a.stdout, strings.Join(envStrings(e.values), "\n"))
	return err
}

var errUsage = errors.New("invalid arguments")
