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
	"strconv"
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
	identity   runIdentity
}

// runIdentity is who a job runs as. Per-user jobs use the invoking account;
// system jobs resolve the target account and drop privileges in the child.
type runIdentity struct {
	username, home, tempDir, lang string
	uid, gid                      uint32
	groups                        []uint32
	drop                          bool
}

func (a application) defaultIdentity() runIdentity {
	username := ""
	if account, err := user.Current(); err == nil {
		username = account.Username
	}
	// Keep the user's locale and per-user temp directory (macOS gives each user
	// a private one). The service may start without LANG, so default to UTF-8.
	lang := os.Getenv("LANG")
	if lang == "" {
		lang = "C.UTF-8"
	}
	return runIdentity{username: username, home: a.home, tempDir: os.TempDir(), lang: lang}
}

func (a application) identityFor(j job) (runIdentity, error) {
	if j.RunAs == "" {
		return a.defaultIdentity(), nil
	}
	if !platformSupportsRunAs() {
		return runIdentity{}, errors.New("run-as is not supported on this platform")
	}
	if !a.system {
		return runIdentity{}, errors.New("run-as requires system mode")
	}
	account, err := user.Lookup(j.RunAs)
	if err != nil {
		return runIdentity{}, fmt.Errorf("run-as %q: %w", j.RunAs, err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return runIdentity{}, fmt.Errorf("run-as %q: invalid uid %q", j.RunAs, account.Uid)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return runIdentity{}, fmt.Errorf("run-as %q: invalid gid %q", j.RunAs, account.Gid)
	}
	if account.HomeDir == "" || !filepath.IsAbs(account.HomeDir) {
		return runIdentity{}, fmt.Errorf("run-as %q: account has no absolute home directory", j.RunAs)
	}
	ids, err := account.GroupIds()
	if err != nil {
		return runIdentity{}, fmt.Errorf("run-as %q: list groups: %w", j.RunAs, err)
	}
	var groups []uint32
	for _, id := range ids {
		value, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return runIdentity{}, fmt.Errorf("run-as %q: invalid group %q", j.RunAs, id)
		}
		if !slices.Contains(groups, uint32(value)) {
			groups = append(groups, uint32(value))
		}
	}
	// Never inherit the daemon's HOME, TMPDIR or LANG. The target account gets
	// its own home and a shared temp directory; config env can override extras.
	return runIdentity{
		username: account.Username, home: account.HomeDir, tempDir: "/tmp", lang: "C.UTF-8",
		uid: uint32(uid), gid: uint32(gid), groups: groups, drop: true,
	}, nil
}

func (a application) environment(j job) (jobEnvironment, error) {
	identity, err := a.identityFor(j)
	if err != nil {
		return jobEnvironment{}, err
	}
	path := defaultPath()
	shell := j.Shell
	if shell == "" {
		shell = defaultShell()
	}
	shell = expandHome(shell, identity.home)
	dir := expandHome(j.Workdir, identity.home)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(identity.home, dir)
	}
	values := map[string]string{
		"HOME": identity.home, "USER": identity.username, "LOGNAME": identity.username,
		"SHELL": shell, "TMPDIR": identity.tempDir, "LANG": identity.lang, "PATH": path, "PWD": dir,
	}
	for _, source := range []map[string]string{a.settings.env, j.Env} {
		for name, value := range source {
			values[name] = expandHome(value, identity.home)
		}
	}
	addPlatformEnv(values)
	return jobEnvironment{dir, shell, values, identity}, nil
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
	exts := executableExtensions()
	if platformIsAbsShell(e.shell) {
		if runtime.GOOS != "windows" {
			return e.shell, nil
		}
		candidates := []string{e.shell}
		if filepath.Ext(e.shell) == "" {
			for _, ext := range exts[1:] {
				candidates = append(candidates, e.shell+ext)
			}
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && isExecutableFile(info) {
				return candidate, nil
			}
		}
		return "", fmt.Errorf("shell %q not found or not executable", e.shell)
	}
	if strings.ContainsAny(e.shell, `/\`) {
		joined := filepath.Join(e.dir, e.shell)
		if runtime.GOOS != "windows" {
			return joined, nil
		}
		candidates := []string{joined}
		if filepath.Ext(joined) == "" {
			for _, ext := range exts[1:] {
				candidates = append(candidates, joined+ext)
			}
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && isExecutableFile(info) {
				return candidate, nil
			}
		}
		return "", fmt.Errorf("shell %q not found on job PATH", e.shell)
	}
	for _, directory := range strings.Split(e.values["PATH"], platformPathSeparator()) {
		if directory == "" {
			continue
		}
		if !filepath.IsAbs(directory) {
			directory = filepath.Join(e.dir, directory)
		}
		for _, ext := range exts {
			path := filepath.Join(directory, e.shell+ext)
			if info, err := os.Stat(path); err == nil && isExecutableFile(info) {
				return path, nil
			}
		}
	}
	return "", fmt.Errorf("shell %q not found on job PATH", e.shell)
}

func (a application) printEnvironment(target string, show bool) error {
	j, err := loadJob(a.root, target)
	if err != nil {
		return err
	}
	e, err := a.environment(j)
	if err != nil {
		return err
	}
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
