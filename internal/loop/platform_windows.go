//go:build windows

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
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	var access uint32
	switch {
	case flag&os.O_RDWR != 0:
		access = windows.GENERIC_READ | windows.GENERIC_WRITE
	case flag&os.O_WRONLY != 0:
		access = windows.GENERIC_WRITE
	default:
		access = windows.GENERIC_READ
	}
	if flag&os.O_CREATE != 0 {
		access |= windows.GENERIC_WRITE
	}
	if flag&os.O_APPEND != 0 {
		if flag&os.O_TRUNC == 0 {
			access &^= windows.GENERIC_WRITE
		}
		access |= windows.FILE_APPEND_DATA | windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA |
			windows.STANDARD_RIGHTS_WRITE | windows.SYNCHRONIZE
	}
	var disposition uint32
	switch {
	case flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0:
		disposition = windows.CREATE_NEW
	case flag&os.O_CREATE != 0 && flag&os.O_TRUNC != 0:
		disposition = windows.CREATE_ALWAYS
	case flag&os.O_CREATE != 0:
		disposition = windows.OPEN_ALWAYS
	case flag&os.O_TRUNC != 0:
		disposition = windows.TRUNCATE_EXISTING
	default:
		disposition = windows.OPEN_EXISTING
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	handle, err := windows.CreateFile(name, access, share, nil, disposition,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		windows.CloseHandle(handle)
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(handle)
		return nil, &os.PathError{Op: "open", Path: path, Err: errors.New("refusing symlink or reparse point")}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func tryLockFile(f *os.File) (bool, error) {
	overlapped := new(windows.Overlapped)
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 0xffffffff, 0xffffffff, overlapped)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return false, nil
	}
	return false, err
}

func renameReplace(from, to string) error {
	fromPtr, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	var last error
	for range 10 {
		err = windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
		if err == nil {
			return nil
		}
		last = err
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return last
}

func replaceExecutable(temp, target string) error {
	old := target + ".old"
	_ = os.Remove(old)
	if err := os.Rename(target, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		// Put the previous executable back rather than leave the install broken.
		_ = os.Rename(old, target)
		return err
	}
	_ = os.Remove(old)
	return nil
}

func cleanupOldExecutable() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

func ownerWritable(info fs.FileInfo, path string) bool {
	processToken := windows.GetCurrentProcessToken()
	tokenUser, err := processToken.GetTokenUser()
	if err != nil {
		return false
	}
	currentSID := tokenUser.User.Sid.String()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false
	}
	ownerOK := owner.String() == currentSID
	if !ownerOK && owner.String() == "S-1-5-32-544" { // Administrators group
		if groups, groupErr := processToken.GetTokenGroups(); groupErr == nil {
			for _, group := range groups.AllGroups() {
				if group.Sid != nil && group.Sid.String() == "S-1-5-32-544" {
					ownerOK = true
					break
				}
			}
		}
	}
	if !ownerOK {
		return false
	}
	dacl, defaulted, err := sd.DACL()
	if err != nil || defaulted || dacl == nil {
		return false
	}
	allowed := map[string]bool{
		currentSID:     true,
		"S-1-5-18":     true, // SYSTEM
		"S-1-5-32-544": true, // Administrators
		"S-1-3-0":      true, // CREATOR OWNER
		"S-1-3-4":      true, // OWNER RIGHTS
	}
	writeMask := uint32(windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
		windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | windows.WRITE_DAC |
		windows.WRITE_OWNER | windows.DELETE | windows.GENERIC_WRITE | windows.GENERIC_ALL)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		if uint32(ace.Mask)&writeMask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !allowed[sid.String()] {
			return false
		}
	}
	return true
}

func permissionHint(path string) string {
	return fmt.Sprintf("%s must be writable only by its owner (check its Windows permissions)", path)
}

func fileOwner(info fs.FileInfo) string {
	if current, err := user.Current(); err == nil {
		return current.Username
	}
	return ""
}

func isRootUser() bool { return false }

func hideConsoleWindow() {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	user32 := windows.NewLazySystemDLL("user32.dll")
	getConsoleWindow := kernel32.NewProc("GetConsoleWindow")
	showWindow := user32.NewProc("ShowWindow")
	hwnd, _, _ := getConsoleWindow.Call()
	if hwnd != 0 {
		_, _, _ = showWindow.Call(hwnd, windows.SW_HIDE)
	}
}

func platformBootID() string {
	elapsed := windows.DurationSinceBoot()
	if elapsed <= 0 {
		return ""
	}
	// Boot time rounded to the minute gives a stable per-boot identifier for
	// normal sessions while failing closed when the platform gives no uptime.
	return time.Now().Add(-elapsed).UTC().Truncate(time.Minute).Format("2006-01-02T15:04Z")
}

func platformLoginIdentity(ctx context.Context) string {
	if id := platformBootID(); id != "" {
		return id
	}
	return "unknown session"
}

func processAlive(pid int) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	event, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return false
	}
	return event == uint32(windows.WAIT_TIMEOUT)
}

type processControl interface {
	signal(Signal) error
	kill() error
	close()
}

type windowsProcess struct {
	cmd *exec.Cmd
	job windows.Handle
}

func attachProcess(cmd *exec.Cmd) (processControl, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("configure job object: %w", err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("open child process: %w", err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		windows.CloseHandle(job)
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("assign process to job object: %w", err)
	}
	return &windowsProcess{cmd: cmd, job: job}, nil
}

func (p *windowsProcess) terminate() error {
	if p.job != 0 {
		return windows.TerminateJobObject(p.job, 1)
	}
	if p.cmd.Process != nil {
		return p.cmd.Process.Kill()
	}
	return nil
}

func (p *windowsProcess) signal(Signal) error { return p.terminate() }
func (p *windowsProcess) kill() error         { return p.terminate() }
func (p *windowsProcess) close() {
	if p.job != 0 {
		windows.CloseHandle(p.job)
		p.job = 0
	}
}

func exitStatus(cmd *exec.Cmd) int {
	if cmd.ProcessState == nil {
		return 1
	}
	return cmd.ProcessState.ExitCode()
}

func (e jobEnvironment) sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}

func platformSupportsRunAs() bool { return false }

func validatePlatformJob(j job) error {
	if j.LoginShell {
		return errors.New("login-shell is not supported on Windows")
	}
	if j.RunAs != "" {
		return errors.New("run-as is not supported on Windows")
	}
	return nil
}

func defaultShell() string { return "cmd.exe" }

func shellArgs(shell, command string, login bool) []string {
	base := strings.ToLower(filepath.Base(shell))
	switch base {
	case "cmd", "cmd.exe":
		return []string{"/D", "/S", "/C", command}
	case "powershell", "powershell.exe", "pwsh", "pwsh.exe":
		return []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command}
	default:
		return []string{"-c", command}
	}
}

func executableExtensions() []string {
	exts := []string{""}
	pathext := strings.ToUpper(os.Getenv("PATHEXT"))
	if pathext == "" {
		pathext = ".COM;.EXE;.BAT;.CMD"
	}
	for _, ext := range strings.Split(pathext, ";") {
		if ext = strings.ToLower(strings.TrimSpace(ext)); ext != "" {
			exts = append(exts, ext)
		}
	}
	return exts
}

func isExecutableFile(info fs.FileInfo) bool { return info.Mode().IsRegular() }

func defaultPath() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return root + `\System32;` + root + `;` + root + `\System32\Wbem;` + root + `\System32\WindowsPowerShell\v1.0`
}

func addPlatformEnv(values map[string]string) {
	values["USERPROFILE"] = values["HOME"]
	values["USERNAME"] = values["USER"]
	values["TEMP"] = values["TMPDIR"]
	values["TMP"] = values["TMPDIR"]
}

func platformPathSeparator() string { return string(os.PathListSeparator) }

func platformIsAbsShell(shell string) bool { return filepath.IsAbs(shell) }

func editorCommand(ctx context.Context, editor, path string) *exec.Cmd {
	comspec := os.Getenv("COMSPEC")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	return exec.CommandContext(ctx, comspec, "/D", "/S", "/C", editor+" \""+path+"\"")
}

func exampleHomeCommand() string { return `'dir "%USERPROFILE%"'` }

func platformPackageManager(path string) string {
	lower := strings.ToLower(path)
	switch {
	case strings.Contains(lower, `\scoop\apps\`):
		return "Scoop"
	case strings.Contains(lower, `\programdata\chocolatey\`):
		return "Chocolatey"
	case strings.Contains(lower, `\program files\`) || strings.Contains(lower, `\program files (x86)\`):
		return "Windows installer"
	}
	return ""
}
