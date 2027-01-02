package loop

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const serviceMarker = "Managed by Loop"

type serviceManager struct {
	platform, binary, path, domain, user string
	call                                 func(context.Context, string, ...string) ([]byte, error)
}

func (a application) manager(platform, binary string) serviceManager {
	s := serviceManager{platform: platform, binary: binary, user: a.account()}
	if platform == "darwin" {
		s.domain = "gui/" + strconv.Itoa(os.Getuid())
		s.path = filepath.Join(a.home, "Library", "LaunchAgents", "loop.daemon.plist")
	}
	if platform == "linux" {
		s.path = filepath.Join(a.home, ".config", "systemd", "user", "loop.service")
	}
	if platform == "windows" {
		s.path = filepath.Join(a.home, ".loop", "loop-task.xml")
		s.domain = "LoopDaemon"
	}
	s.call = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	return s
}

func (s serviceManager) unit() string {
	if s.platform == "windows" {
		user := s.user
		if user == "" {
			user = "current user"
		}
		return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!-- Managed by Loop -->
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Loop user scheduler</Description></RegistrationInfo>
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled><UserId>%s</UserId></LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>daemon --hidden</Arguments>
    </Exec>
  </Actions>
</Task>
`, html.EscapeString(user), html.EscapeString(user), html.EscapeString(s.binary))
	}
	if s.platform == "darwin" {
		return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!-- Managed by Loop -->
<plist version="1.0">
<dict>
<key>Label</key><string>loop.daemon</string>
<key>ProgramArguments</key><array><string>%s</string><string>daemon</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
</dict>
</plist>
`, html.EscapeString(s.binary))
	}
	path := strings.ReplaceAll(strings.ReplaceAll(s.binary, "%", "%%"), "$", "$$")
	return fmt.Sprintf(`# Managed by Loop
[Unit]
Description=Loop user scheduler

[Service]
ExecStart=%q daemon
Restart=on-failure
KillMode=mixed
TimeoutStopSec=15s

[Install]
WantedBy=default.target
`, path)
}

func (a application) confirm(message string) error {
	fmt.Fprintf(a.stderr, "%s [y/N] ", message)
	if a.stdin == nil {
		return errors.New("confirmation requires input")
	}
	scanner := bufio.NewScanner(a.stdin)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return err
		}
		return errors.New("confirmation declined")
	}
	switch strings.TrimSpace(strings.ToLower(scanner.Text())) {
	case "y", "yes":
		return nil
	default:
		return errors.New("confirmation declined")
	}
}

func (s serviceManager) invoke(ctx context.Context, name string, args ...string) error {
	body, err := s.call(ctx, name, args...)
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(body)))
}

func (s serviceManager) nativeState(ctx context.Context) (loaded bool, pid int, err error) {
	if s.platform == "windows" {
		if _, err := s.call(ctx, "schtasks", "/Query", "/TN", s.domain, "/XML"); err != nil {
			return false, 0, nil
		}
		return true, 0, nil
	}
	if s.platform == "darwin" {
		body, err := s.call(ctx, "launchctl", "print", s.domain+"/loop.daemon")
		if err != nil {
			if strings.Contains(string(body), "Could not find service") || strings.Contains(string(body), "No such process") {
				return false, 0, nil
			}
			return false, 0, fmt.Errorf("launchctl print: %w (%s)", err, strings.TrimSpace(string(body)))
		}
		for line := range strings.Lines(string(body)) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "pid = "); ok {
				pid, _ = strconv.Atoi(strings.TrimSpace(value))
				break
			}
		}
		return true, pid, nil
	}
	body, err := s.call(ctx, "systemctl", "--user", "show", "--property=LoadState", "--property=MainPID", "loop.service")
	if err != nil {
		return false, 0, fmt.Errorf("systemctl --user show: %w (%s)", err, strings.TrimSpace(string(body)))
	}
	for line := range strings.Lines(string(body)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "LoadState":
			loaded = value != "not-found"
		case "MainPID":
			pid, _ = strconv.Atoi(value)
		}
	}
	return loaded, pid, nil
}

// startsAtLogin reports whether the service manager will start Loop at login:
// launchctl disable and systemctl --user disable both turn that off.
func (s serviceManager) startsAtLogin(ctx context.Context) (bool, error) {
	if s.platform == "windows" {
		body, err := s.call(ctx, "schtasks", "/Query", "/TN", s.domain, "/XML")
		if err != nil {
			return false, nil
		}
		lower := strings.ToLower(string(body))
		return !strings.Contains(lower, "<enabled>false</enabled>"), nil
	}
	if s.platform == "darwin" {
		body, err := s.call(ctx, "launchctl", "print-disabled", s.domain)
		if err != nil {
			return false, fmt.Errorf("launchctl print-disabled: %w (%s)", err, strings.TrimSpace(string(body)))
		}
		for line := range strings.Lines(string(body)) {
			if label, state, ok := strings.Cut(strings.TrimSpace(line), "=>"); ok && strings.TrimSpace(label) == `"loop.daemon"` {
				state = strings.TrimSpace(state)
				return state != "disabled" && state != "true", nil
			}
		}
		return true, nil
	}
	// is-enabled exits non-zero for disabled units, so read the answer first.
	body, err := s.call(ctx, "systemctl", "--user", "is-enabled", "loop.service")
	switch strings.TrimSpace(string(body)) {
	case "enabled", "enabled-runtime", "linked", "linked-runtime":
		return true, nil
	case "disabled", "masked", "masked-runtime", "static", "indirect":
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("systemctl --user is-enabled: %w (%s)", err, strings.TrimSpace(string(body)))
	}
	return false, nil
}

func (a application) staleService() string {
	binary, err := os.Executable()
	if err != nil {
		return ""
	}
	s := a.manager(runtime.GOOS, binary)
	if s.path == "" {
		return ""
	}
	body, err := os.ReadFile(s.path)
	if err == nil && strings.Contains(string(body), serviceMarker) && !bytes.Equal(body, []byte(s.unit())) {
		return "Loop service definition differs from this binary. Reinstall with loop service install."
	}
	return ""
}

func (a application) service(ctx context.Context, s serviceManager, action string) error {
	if s.path == "" {
		return fmt.Errorf("per-user service is unsupported on %s; use loop daemon", s.platform)
	}
	if s.platform == "linux" {
		if _, err := s.call(ctx, "systemctl", "--user", "show-environment"); err != nil {
			return fmt.Errorf("user systemd is not available on this system (Alpine/OpenRC and minimal containers often lack it); run loop daemon under your own user supervisor: %w", err)
		}
	}
	body, readErr := os.ReadFile(s.path)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if action == "status" {
		loaded, pid, err := s.nativeState(ctx)
		if err != nil {
			return err
		}
		info, _, err := a.daemonStatus()
		if err != nil {
			return err
		}
		if s.platform == "windows" && pid == 0 && info.PID > 0 {
			pid = info.PID
		}
		heartbeat := "-"
		if pid != 0 && info.PID == pid && !info.Heartbeat.IsZero() {
			heartbeat = time.Since(info.Heartbeat).Round(time.Second).String() + " ago"
		}
		atLogin := false
		if exists {
			if atLogin, err = s.startsAtLogin(ctx); err != nil {
				return err
			}
		}
		t := table{style: a.out}
		yes := func(ok bool) cell {
			if ok {
				return t.paint("yes", a.out.green)
			}
			return t.paint("no", a.out.yellow)
		}
		process := t.paint("-", a.out.dim)
		if pid != 0 {
			process = t.paint(fmt.Sprint(pid), func(s string) string { return s })
		}
		t.row(t.paint("installed", a.out.dim), yes(exists))
		t.row(t.paint("enabled", a.out.dim), yes(atLogin))
		t.row(t.paint("loaded", a.out.dim), yes(loaded))
		t.row(t.paint("PID", a.out.dim), process)
		t.row(t.paint("heartbeat", a.out.dim), heartbeat)
		t.row(t.paint("file", a.out.dim), s.path)
		t.write(a.stdout)
		if !exists {
			fmt.Fprintf(a.stdout, "\nThe service is not installed. Run %s to run enabled jobs in the background at login.\n", a.out.bold("loop service enable"))
		}
		if exists && !bytes.Equal(body, []byte(s.unit())) {
			fmt.Fprintln(a.stdout, "Service definition differs from this binary. Review it and run loop service install.")
		}
		return nil
	}
	installing := action == "install" || action == "enable"
	if !installing && !exists {
		return errors.New("service is not installed; use loop service enable")
	}
	if exists && !strings.Contains(string(body), serviceMarker) {
		return fmt.Errorf("service file %s is not managed by Loop", s.path)
	}

	serviceLock, err := acquire(filepath.Join(a.files.stateDir, "service.lock"), false)
	if err != nil {
		return err
	}
	defer serviceLock.Close()
	loaded, _, err := s.nativeState(ctx)
	if err != nil && !(s.platform == "darwin" && installing && !exists) {
		return fmt.Errorf("%w; use loop daemon if the user service manager is unavailable", err)
	}
	if err := a.confirm(fmt.Sprintf("%s the per-user Loop service at %s?", action, s.path)); err != nil {
		return err
	}
	if installing {
		return a.installService(ctx, s, loaded, body)
	}
	if s.platform == "windows" {
		return a.windowsServiceAction(ctx, s, action)
	}
	if s.platform == "darwin" {
		target := s.domain + "/loop.daemon"
		switch action {
		case "disable":
			// Record the override first so launchd does not start it at login.
			if err := s.invoke(ctx, "launchctl", "disable", target); err != nil {
				return err
			}
			if loaded {
				return s.invoke(ctx, "launchctl", "bootout", target)
			}
			return nil
		case "start":
			if !loaded {
				return s.invoke(ctx, "launchctl", "bootstrap", s.domain, s.path)
			}
			return s.invoke(ctx, "launchctl", "kickstart", target)
		case "restart":
			if !loaded {
				return s.invoke(ctx, "launchctl", "bootstrap", s.domain, s.path)
			}
			return s.invoke(ctx, "launchctl", "kickstart", "-k", target)
		case "stop", "uninstall":
			if loaded {
				if err := s.invoke(ctx, "launchctl", "bootout", target); err != nil {
					return err
				}
			}
		}
	} else {
		if action == "uninstall" || action == "disable" {
			if err := s.invoke(ctx, "systemctl", "--user", "disable", "--now", "loop.service"); err != nil {
				return err
			}
		} else {
			return s.invoke(ctx, "systemctl", "--user", action, "loop.service")
		}
	}
	if action == "uninstall" {
		if err := os.Remove(s.path); err != nil {
			return err
		}
		if s.platform == "linux" {
			return s.invoke(ctx, "systemctl", "--user", "daemon-reload")
		}
	}
	return nil
}

func (a application) windowsServiceAction(ctx context.Context, s serviceManager, action string) error {
	switch action {
	case "disable":
		if err := s.invoke(ctx, "schtasks", "/Change", "/TN", s.domain, "/DISABLE"); err != nil {
			return err
		}
		_ = s.invoke(ctx, "schtasks", "/End", "/TN", s.domain)
		return nil
	case "start":
		return s.invoke(ctx, "schtasks", "/Run", "/TN", s.domain)
	case "stop":
		return s.invoke(ctx, "schtasks", "/End", "/TN", s.domain)
	case "restart":
		_ = s.invoke(ctx, "schtasks", "/End", "/TN", s.domain)
		return s.invoke(ctx, "schtasks", "/Run", "/TN", s.domain)
	case "uninstall":
		_ = s.invoke(ctx, "schtasks", "/End", "/TN", s.domain)
		if err := s.invoke(ctx, "schtasks", "/Delete", "/TN", s.domain, "/F"); err != nil {
			return err
		}
		return os.Remove(s.path)
	}
	return fmt.Errorf("unsupported service action %q", action)
}

func (s serviceManager) restart(ctx context.Context) error {
	switch s.platform {
	case "windows":
		_ = s.invoke(ctx, "schtasks", "/End", "/TN", s.domain)
		return s.invoke(ctx, "schtasks", "/Run", "/TN", s.domain)
	case "darwin":
		return s.invoke(ctx, "launchctl", "kickstart", "-k", s.domain+"/loop.daemon")
	default:
		return s.invoke(ctx, "systemctl", "--user", "restart", "loop.service")
	}
}

func (a application) installService(ctx context.Context, s serviceManager, loaded bool, previous []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	write := func(body []byte) error {
		return replaceFile(s.path, func(w io.Writer) error { _, err := w.Write(body); return err })
	}
	if s.platform == "windows" {
		if err := write([]byte(s.unit())); err != nil {
			return err
		}
		err := s.invoke(ctx, "schtasks", "/Create", "/TN", s.domain, "/XML", s.path, "/F")
		if err == nil {
			err = s.invoke(ctx, "schtasks", "/Run", "/TN", s.domain)
		}
		if err != nil {
			if previous == nil {
				_ = s.invoke(ctx, "schtasks", "/Delete", "/TN", s.domain, "/F")
				return errors.Join(err, os.Remove(s.path))
			}
			var restoreErr error
			if restoreErr = write(previous); restoreErr == nil {
				restoreErr = s.invoke(ctx, "schtasks", "/Create", "/TN", s.domain, "/XML", s.path, "/F")
			}
			return errors.Join(err, restoreErr)
		}
		fmt.Fprintln(a.stdout, s.path)
		return nil
	}
	if err := write([]byte(s.unit())); err != nil {
		return err
	}
	var err error
	if s.platform == "darwin" {
		// Clear any launchctl disable override, or bootstrap refuses the service.
		err = s.invoke(ctx, "launchctl", "enable", s.domain+"/loop.daemon")
		if err == nil && loaded {
			err = s.invoke(ctx, "launchctl", "bootout", s.domain+"/loop.daemon")
		}
		if err == nil {
			err = s.invoke(ctx, "launchctl", "bootstrap", s.domain, s.path)
		}
	} else {
		err = s.invoke(ctx, "systemctl", "--user", "daemon-reload")
		if err == nil {
			err = s.invoke(ctx, "systemctl", "--user", "enable", "--now", "loop.service")
		}
		if err == nil && loaded {
			err = s.invoke(ctx, "systemctl", "--user", "restart", "loop.service")
		}
	}
	if err != nil {
		if previous == nil {
			return errors.Join(err, os.Remove(s.path))
		}
		restoreErr := write(previous)
		if restoreErr == nil {
			if s.platform == "linux" {
				restoreErr = s.invoke(ctx, "systemctl", "--user", "daemon-reload")
			} else if loaded {
				active, _, checkErr := s.nativeState(ctx)
				if checkErr == nil && !active {
					restoreErr = s.invoke(ctx, "launchctl", "bootstrap", s.domain, s.path)
				}
			}
		}
		return errors.Join(err, restoreErr)
	}
	fmt.Fprintln(a.stdout, s.path)
	return nil
}
