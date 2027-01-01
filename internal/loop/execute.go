package loop

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxOutput   = 64 << 10
	stopTimeout = 2 * time.Second
)

type Signal syscall.Signal

func (s Signal) Error() string {
	return syscall.Signal(s).String()
}

func interruptSignal(ctx context.Context) syscall.Signal {
	var signal Signal
	if errors.As(context.Cause(ctx), &signal) {
		return syscall.Signal(signal)
	}
	return syscall.SIGTERM
}

type capture struct {
	terminal  io.Writer
	body      bytes.Buffer
	truncated bool
}

func (c *capture) Write(data []byte) (int, error) {
	length := min(len(data), maxOutput-c.body.Len())
	c.body.Write(data[:length])
	c.truncated = c.truncated || length < len(data)
	c.terminal.Write(data)
	return len(data), nil
}

func (a application) attempt(ctx context.Context, j job, trigger string) (int, error) {
	return a.runAttempt(ctx, j, trigger, false)
}

func (a application) runAttempt(ctx context.Context, j job, trigger string, recordOverlap bool) (int, error) {
	return a.runAttemptWithStop(ctx, ctx, j, trigger, recordOverlap)
}

// runAttemptWithStop uses joinCtx for executing the command and stopCtx for
// waiting between retries (and future queued starts). Disabling or retiring a
// worker cancels stopCtx so backoff ends promptly, while the current command
// keeps its documented behaviour of finishing first.
func (a application) runAttemptWithStop(ctx, stopCtx context.Context, j job, trigger string, recordOverlap bool) (int, error) {
	if stopCtx == nil {
		stopCtx = ctx
	}
	lock, err := a.files.stateLock(j.ID, "run", false)
	if err == nil {
		if err = a.files.recoverPending(j.ID); err != nil {
			lock.Close()
		}
	}
	if errors.Is(err, errBusy) {
		if trigger != "once" {
			if recordOverlap {
				now := time.Now().UTC()
				return 0, a.files.append(runRecord{JobID: j.ID, RunID: newRunID(now), Trigger: trigger, Result: "skipped", Error: "previous run still active", StartedAt: now, FinishedAt: now})
			}
			return 0, nil
		}
		return 1, fmt.Errorf("%s is already running", j.ID)
	}
	if err != nil {
		return 1, err
	}
	defer lock.Close()

	var previous runRecord
	if j.NotifyCondition == "change" {
		if err := a.files.recent(j.ID, func(r runRecord) bool {
			if r.Result != "" || r.Interrupted || r.Interim {
				return true
			}
			previous = r
			return false
		}); err != nil {
			a.report(err)
		}
	}

	base, err := parseDuration(j.RetryDelay)
	if err != nil {
		base = 30 * time.Second
	}
	delay := base
	for attempt := 1; ; attempt++ {
		record, attempted, runErr := a.execute(ctx, j, trigger, attempt)
		if !attempted {
			return 0, runErr
		}
		// The run lock stays held between retries: a retrying job is still
		// running, so scheduled triggers are skipped and loop once reports busy.
		retry := record.ExitStatus != 0 && !record.Interrupted && attempt <= j.Retries && ctx.Err() == nil && stopCtx.Err() == nil
		record.Interim = retry
		if err := a.files.append(record); err != nil {
			return record.ExitStatus, errors.Join(runErr, fmt.Errorf("save run history: %w", err))
		}
		if err := a.files.clearPending(record); err != nil {
			return record.ExitStatus, err
		}
		if !retry {
			if j.shouldNotify(record, previous) && ctx.Err() == nil {
				a.notifyResult(ctx, j, record)
			}
			return record.ExitStatus, runErr
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return record.ExitStatus, runErr
		case <-stopCtx.Done():
			timer.Stop()
			return record.ExitStatus, runErr
		case <-timer.C:
		}
		delay = nextRetryDelay(delay, base)
	}
}

// maxRetryDelay caps exponential backoff unless retry-delay itself is longer.
const maxRetryDelay = time.Hour

func nextRetryDelay(delay, base time.Duration) time.Duration {
	limit := max(base, maxRetryDelay)
	if delay >= limit/2 {
		return limit
	}
	return delay * 2
}

func (f files) clearPending(record runRecord) error {
	return f.updateState(record.JobID, func(state *jobState) error {
		if state.Pending != nil && state.Pending.RunID == record.RunID {
			state.Pending, state.PendingPID, state.PendingBoot = nil, 0, ""
		}
		return nil
	})
}

// The caller holds the per-job run lock. A saved pending result therefore
// belongs to an earlier process, or to a run whose record is already durable.
// If that earlier process died and left its command running, the run is still
// active: report errBusy until the orphaned command exits.
func (f files) recoverPending(id string) error {
	state, err := f.state(id)
	if err != nil || state.Pending == nil {
		return err
	}
	currentBoot := bootID()
	// Fail closed when boot identity is unavailable: never assume a PID from
	// an earlier boot belongs to this one.
	if state.PendingPID > 0 && currentBoot != "" && state.PendingBoot == currentBoot && processAlive(state.PendingPID) {
		return errBusy
	}
	record := *state.Pending
	found := false
	if err := f.recent(id, func(r runRecord) bool {
		found = r.RunID == record.RunID
		return !found
	}); err != nil {
		return err
	}
	if !found {
		record.FinishedAt = time.Now().UTC()
		record.Result, record.Error, record.ExitStatus = "unknown", "runner stopped before recording the outcome", -1
		if err := f.append(record); err != nil {
			return err
		}
	}
	return f.clearPending(record)
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

var (
	bootOnce  sync.Once
	bootValue string
)

// bootID identifies the current boot, so a PID saved before a reboot is never
// mistaken for a live process.
func bootID() string {
	bootOnce.Do(func() {
		var body []byte
		if runtime.GOOS == "darwin" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			body, _ = exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "kern.bootsessionuuid").Output()
		} else {
			body, _ = os.ReadFile("/proc/sys/kernel/random/boot_id")
		}
		bootValue = strings.TrimSpace(string(body))
	})
	return bootValue
}

func (a application) execute(ctx context.Context, j job, trigger string, attempt int) (runRecord, bool, error) {
	stdout := &capture{terminal: a.stdout}
	stderr := &capture{terminal: a.stderr}
	if a.supervising {
		stdout.terminal, stderr.terminal = io.Discard, io.Discard
	}
	record := runRecord{JobID: j.ID, Trigger: trigger, StartedAt: time.Now().UTC(), Attempt: attempt}
	record.RunID = newRunID(record.StartedAt)
	e, err := a.environment(j)
	if err != nil {
		record.ExitStatus, record.Error, record.FinishedAt = 126, err.Error(), time.Now().UTC()
		return record, true, err
	}
	e.values["LOOP_JOB_ID"] = j.ID
	e.values["LOOP_TRIGGER"] = trigger
	e.values["LOOP_RUN_ID"] = record.RunID
	shell, err := e.shellPath()
	if err != nil {
		record.ExitStatus, record.Error, record.FinishedAt = 126, err.Error(), time.Now().UTC()
		return record, true, err
	}
	args := []string{"-c", j.Run}
	if j.LoginShell {
		args = []string{"-l", "-c", j.Run}
	}
	cmd := exec.Command(shell, args...)
	cmd.Dir, cmd.Env = e.dir, envStrings(e.values)
	cmd.SysProcAttr = e.sysProcAttr()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = stopTimeout

	attempted, err := a.start(ctx, cmd, record, j.source, trigger != "once" && attempt == 1)
	if !attempted {
		return runRecord{}, false, err
	}

	if err != nil {
		record.ExitStatus = 126
	} else {
		var interrupted bool
		runCtx := ctx
		if timeout, _ := parseDuration(j.Timeout); timeout > 0 {
			var cancel context.CancelFunc
			runCtx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		err, interrupted = waitCommand(runCtx, cmd)
		record.TimedOut = interrupted && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		record.Interrupted = interrupted
		record.ExitStatus = 1
		if state := cmd.ProcessState; state != nil {
			record.ExitStatus = state.ExitCode()
			if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				record.ExitStatus = 128 + int(status.Signal())
			}
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			err = nil
		}
	}

	if record.TimedOut {
		record.ExitStatus = 124
		record.Interrupted = false
	}
	if err != nil {
		record.Error = err.Error()
	}
	record.FinishedAt = time.Now().UTC()
	record.DurationMS = record.FinishedAt.Sub(record.StartedAt).Milliseconds()
	record.Stdout, record.Stderr = stdout.body.String(), stderr.body.String()
	record.StdoutTruncated, record.StderrTruncated = stdout.truncated, stderr.truncated
	return record, true, err
}

func (a application) start(ctx context.Context, cmd *exec.Cmd, record runRecord, source string, scheduled bool) (bool, error) {
	lock, err := a.files.stateLock(record.JobID, "state", true)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	state, err := a.files.state(record.JobID)
	if err != nil {
		return false, err
	}
	enabled := state.enabled()
	if source != "" {
		f, err := os.OpenInRoot(a.root, filepath.Join("loops", source))
		if errors.Is(err, os.ErrNotExist) {
			if scheduled {
				return false, nil
			}
		} else if err != nil {
			return false, err
		} else {
			f.Close()
			var current job
			if readYAML(a.root, filepath.Join("loops", source), &current) == nil && current.Enabled != nil {
				enabled = *current.Enabled
			}
		}
	}
	if ctx.Err() != nil || scheduled && !enabled {
		return false, nil
	}
	state.Pending = &record
	if err := writeJSON(a.files.statePath(record.JobID), state); err != nil {
		return false, err
	}
	if err := cmd.Start(); err != nil {
		return true, err
	}
	// The command is running, so a failure to save its PID only weakens crash
	// recovery and must not fail the run.
	state.PendingPID, state.PendingBoot = cmd.Process.Pid, bootID()
	if err := writeJSON(a.files.statePath(record.JobID), state); err != nil {
		a.report(fmt.Errorf("save %s process ID: %w", record.JobID, err))
	}
	return true, nil
}

func waitCommand(ctx context.Context, cmd *exec.Cmd) (error, bool) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return err, false
	case <-ctx.Done():
		group := -cmd.Process.Pid
		syscall.Kill(group, interruptSignal(ctx))
		timer := time.NewTimer(stopTimeout)
		defer timer.Stop()
		select {
		case err := <-done:
			// The shell can exit before descendants that ignore the signal.
			syscall.Kill(group, syscall.SIGKILL)
			return err, true
		case <-timer.C:
			syscall.Kill(group, syscall.SIGKILL)
			return <-done, true
		}
	}
}

func (j job) shouldNotify(record, previous runRecord) bool {
	if !j.Notify && j.NotifyCommand == "" && j.NotifyWebhook == "" {
		return false
	}
	if j.NotifyCondition == "change" {
		return previous.JobID != "" && record.failed() != previous.failed()
	}
	return j.NotifyCondition == "always" ||
		j.NotifyCondition == "success" && !record.failed() ||
		j.NotifyCondition == "failure" && record.failed()
}

func desktopNotify(ctx context.Context, name string, record runRecord) error {
	if runtime.GOOS != "darwin" {
		return errors.New("desktop notifications are available on macOS")
	}
	result := "Completed successfully"
	if record.ExitStatus != 0 || record.Error != "" {
		result = fmt.Sprintf("Run failed (exit status %d)", record.ExitStatus)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	const script = `on run argv
		display notification (item 2 of argv) with title (item 1 of argv)
	end run`
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-", name, result)
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		if len(output) == 0 {
			return err
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func newRunID(now time.Time) string {
	return now.UTC().Format("20060102T150405.000000000Z") + "-" + strings.ToLower(rand.Text()[:6])
}
