package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"time"
)

func (a application) notifyResult(ctx context.Context, j job, r runRecord) {
	// Desktop notifications are macOS only. Ignore notify: true elsewhere so a
	// portable job file does not log the same error on every run.
	if j.Notify && runtime.GOOS == "darwin" && !a.system {
		if err := a.notify(ctx, j.Name, r); err != nil {
			a.report(fmt.Errorf("notify %s: %w", j.ID, err))
		}
	}
	if j.NotifyCommand != "" {
		if err := a.notifyCommand(ctx, j, r); err != nil {
			a.report(fmt.Errorf("notify-command %s: %w", j.ID, err))
		}
	}
	if j.NotifyWebhook != "" {
		if err := sendWebhook(ctx, j, r); err != nil {
			a.report(fmt.Errorf("notify-webhook %s: %w", j.ID, err))
		}
	}
}

func (a application) notifyCommand(ctx context.Context, j job, r runRecord) error {
	e, err := a.environment(j)
	if err != nil {
		return err
	}
	shell, err := e.shellPath()
	if err != nil {
		return err
	}
	args := []string{"-c", j.NotifyCommand}
	if j.LoginShell {
		args = append([]string{"-l"}, args...)
	}
	cmd := exec.Command(shell, args...)
	cmd.Dir, cmd.WaitDelay = e.dir, stopTimeout
	cmd.SysProcAttr = e.sysProcAttr()
	e.values["LOOP_JOB_ID"], e.values["LOOP_RESULT"], e.values["LOOP_RUN_ID"] = j.ID, r.result(), r.id()
	e.values["LOOP_EXIT_STATUS"], e.values["LOOP_DURATION_MS"] = strconv.Itoa(r.ExitStatus), strconv.FormatInt(r.duration().Milliseconds(), 10)
	cmd.Env = envStrings(e.values)
	if err := cmd.Start(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err, interrupted := waitCommand(ctx, cmd)
	if interrupted {
		return ctx.Err()
	}
	return err
}

func sendWebhook(ctx context.Context, j job, r runRecord) error {
	body := map[string]any{
		"job_id": j.ID, "name": j.Name, "result": r.result(), "exit_status": r.ExitStatus,
		"duration_ms": r.duration().Milliseconds(), "run_id": r.id(),
	}
	if j.NotifyIncludeOutput {
		body["stdout"], body["stderr"] = r.Stdout, r.Stderr
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, j.NotifyWebhook, bytes.NewReader(payload))
	if err != nil {
		return errors.New("invalid webhook request")
	}
	request.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("webhook request failed")
	}
	defer response.Body.Close()
	io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return nil
}
