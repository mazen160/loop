//go:build !windows

package loop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func openNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
}

func tryLockFile(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		case err != nil:
			return false, err
		default:
			return true, nil
		}
	}
}

func renameReplace(from, to string) error { return os.Rename(from, to) }

func replaceExecutable(temp, target string) error { return os.Rename(temp, target) }

func cleanupOldExecutable() {}

func ownerWritable(info fs.FileInfo, path string) bool {
	perm := info.Mode().Perm()
	if perm&0o002 != 0 {
		return false
	}
	if perm&0o020 == 0 {
		return true
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return false
	}
	account, err := user.Current()
	gid := strconv.FormatUint(uint64(stat.Gid), 10)
	if err != nil || account.Gid != gid {
		return false
	}
	group, err := user.LookupGroupId(gid)
	return err == nil && group.Name == account.Username
}

func permissionHint(path string) string {
	return fmt.Sprintf("%s must be writable only by its owner; run chmod go-w %s", path, path)
}

func fileOwner(info fs.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	uid := strconv.FormatUint(uint64(st.Uid), 10)
	if u, err := user.LookupId(uid); err == nil {
		return u.Username
	}
	return uid
}

func isRootUser() bool { return os.Geteuid() == 0 }

func hideConsoleWindow() {}

func platformBootID() string {
	var body []byte
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		body, _ = exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "kern.bootsessionuuid").Output()
	} else {
		body, _ = os.ReadFile("/proc/sys/kernel/random/boot_id")
	}
	return strings.TrimSpace(string(body))
}

func platformLoginIdentity(ctx context.Context) string {
	session := platformBootID()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if account, err := user.Current(); err == nil {
		if output, err := exec.CommandContext(ctx, "/usr/bin/who").Output(); err == nil {
			for line := range strings.Lines(string(output)) {
				parts := strings.Fields(line)
				if len(parts) > 2 && parts[0] == account.Username && (parts[1] == "console" || strings.HasPrefix(parts[1], "tty")) {
					session += "\n" + strings.TrimSpace(line)
					break
				}
			}
		}
	}
	if session == "" {
		session = "unknown session"
	}
	return session
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

type processControl interface {
	signal(Signal) error
	kill() error
	close()
}

type unixProcess struct{ cmd *exec.Cmd }

func attachProcess(cmd *exec.Cmd) (processControl, error) {
	return &unixProcess{cmd: cmd}, nil
}

func (p *unixProcess) signal(sig Signal) error {
	if p.cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-p.cmd.Process.Pid, syscall.Signal(sig))
}

func (p *unixProcess) kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
}

func (p *unixProcess) close() {}

func exitStatus(cmd *exec.Cmd) int {
	state := cmd.ProcessState
	if state == nil {
		return 1
	}
	code := state.ExitCode()
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal())
	}
	return code
}

func (e jobEnvironment) sysProcAttr() *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Setpgid: true}
	if e.identity.drop {
		attr.Credential = &syscall.Credential{Uid: e.identity.uid, Gid: e.identity.gid, Groups: e.identity.groups}
	}
	return attr
}

func platformSupportsRunAs() bool     { return true }
func validatePlatformJob(j job) error { return nil }

func defaultShell() string {
	if runtime.GOOS == "linux" {
		if info, err := os.Stat("/bin/bash"); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return "/bin/sh"
		}
	}
	return "/bin/bash"
}

func shellArgs(shell, command string, login bool) []string {
	if login {
		return []string{"-l", "-c", command}
	}
	return []string{"-c", command}
}

func defaultPath() string {
	path := "/usr/local/bin:/usr/bin:/bin"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		path = "/opt/homebrew/bin:" + path
	}
	return path
}

func executableExtensions() []string { return []string{""} }

func isExecutableFile(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func addPlatformEnv(values map[string]string) {}

func platformPathSeparator() string { return string(os.PathListSeparator) }

func platformIsAbsShell(shell string) bool { return filepath.IsAbs(shell) }

func editorCommand(ctx context.Context, editor, path string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", "exec "+editor+" \"$1\"", "loop edit", path)
}

func exampleHomeCommand() string { return `'ls -ah1l "$HOME"` + "'" }

func platformPackageManager(path string) string {
	resolved := path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		resolved = real
	}
	if strings.Contains(resolved, "/Cellar/") {
		return "Homebrew"
	}
	if strings.HasPrefix(resolved, "/nix/store/") {
		return "Nix"
	}
	tools := []struct {
		name, label string
		args        func(string) []string
	}{
		{"dpkg-query", "dpkg", func(p string) []string { return []string{"-S", p} }},
		{"rpm", "rpm", func(p string) []string { return []string{"-qf", p} }},
		{"apk", "apk", func(p string) []string { return []string{"info", "--who-owns", p} }},
	}
	for _, tool := range tools {
		toolPath, err := exec.LookPath(tool.name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		checkErr := exec.CommandContext(ctx, toolPath, tool.args(resolved)...).Run()
		cancel()
		if checkErr == nil {
			return tool.label
		}
	}
	for _, dir := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/lib", "/lib"} {
		if resolved == dir || strings.HasPrefix(resolved, dir+"/") {
			return "system package manager"
		}
	}
	return ""
}
