package loop

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

var errBusy = errors.New("lock is held by another Loop process")

const busyRetry = 100 * time.Millisecond

type files struct {
	stateDir string
	logDir   string
}

func acquire(path string, wait bool) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := openNoFollow(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// lockHeld probes by taking a lock for an instant, so a non-blocking
	// caller retries briefly before reporting the lock as busy.
	deadline := time.Now().Add(busyRetry)
	for {
		locked, err := tryLockFile(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if locked {
			return f, nil
		}
		if !wait && time.Now().After(deadline) {
			f.Close()
			return nil, errBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f files) stateLock(id, purpose string, wait bool) (*os.File, error) {
	return acquire(filepath.Join(f.stateDir, id+"."+purpose+".lock"), wait)
}

type scheduleIntent struct {
	RunID      string    `json:"run_id"`
	Trigger    string    `json:"trigger"`
	Due        time.Time `json:"due"`
	RecordedAt time.Time `json:"recorded_at"`
}

type jobState struct {
	Enabled         *bool           `json:"enabled,omitempty"`
	LastScheduledAt time.Time       `json:"last_scheduled_at,omitzero"`
	EnabledAt       time.Time       `json:"enabled_at,omitzero"`
	Schedule        string          `json:"schedule,omitempty"`
	Pending         *runRecord      `json:"pending,omitempty"`
	PendingPID      int             `json:"pending_pid,omitempty"`
	PendingBoot     string          `json:"pending_boot,omitempty"`
	Intent          *scheduleIntent `json:"intent,omitempty"`
	Source          string          `json:"source,omitempty"`
}

func (f files) statePath(id string) string { return filepath.Join(f.stateDir, id+".json") }

func (f files) state(id string) (jobState, error) {
	path := f.statePath(id)
	var state jobState
	err := readJSON(path, &state)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	return state, err
}

// A job runs on a schedule only after loop schedule enable. A missing record
// means the job has never been enabled.
func (s jobState) enabled() bool { return s.Enabled != nil && *s.Enabled }

func (f files) enabled(id string) (bool, error) {
	state, err := f.state(id)
	return state.enabled(), err
}

// jobEnabled makes the YAML enabled field authoritative when it is present.
// Jobs without the field keep using the state file.
func (a application) jobEnabled(j job) (bool, error) {
	if j.Enabled != nil {
		return *j.Enabled, nil
	}
	return a.files.enabled(j.ID)
}

// syncJobEnabled mirrors YAML declared enablement into state, recording
// EnabledAt on the disabled -> enabled transition so paused periods are not
// replayed as missed occurrences.
func (a application) syncJobEnabled(j job) (bool, error) {
	if j.Enabled == nil {
		return a.files.enabled(j.ID)
	}
	return a.files.syncDeclaredEnabled(j.ID, *j.Enabled)
}

func (f files) syncDeclaredEnabled(id string, declared bool) (bool, error) {
	lock, err := f.stateLock(id, "state", true)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	state, err := f.state(id)
	if err != nil {
		return false, err
	}
	if state.Enabled != nil && *state.Enabled == declared {
		return declared, nil
	}
	if declared && !state.enabled() {
		state.EnabledAt = time.Now().UTC()
	}
	state.Enabled = &declared
	return declared, writeJSON(f.statePath(id), state)
}

// recordIntent atomically persists both the schedule cursor and the intent to
// run an occurrence. A crash between this write and process start is recovered
// as an explicit unknown record instead of silently losing the run.
func (f files) recordIntent(id, signature string, due time.Time, trigger string) error {
	return f.updateState(id, func(state *jobState) error {
		state.LastScheduledAt, state.Schedule = due.UTC(), signature
		now := time.Now().UTC()
		state.Intent = &scheduleIntent{RunID: newRunID(now), Trigger: trigger, Due: due.UTC(), RecordedAt: now}
		return nil
	})
}

func (f files) clearIntent(id string) error {
	lock, err := f.stateLock(id, "state", true)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := f.state(id)
	if err != nil || state.Intent == nil {
		return err
	}
	state.Intent = nil
	return writeJSON(f.statePath(id), state)
}

func (f files) recoverIntent(id string) error {
	lock, err := f.stateLock(id, "state", true)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := f.state(id)
	if err != nil || state.Intent == nil {
		return err
	}
	intent := *state.Intent
	found := false
	if err := f.recent(id, func(r runRecord) bool {
		if r.RunID == intent.RunID {
			found = true
			return false
		}
		return true
	}); err != nil {
		return err
	}
	if !found {
		now := time.Now().UTC()
		record := runRecord{
			JobID: id, RunID: intent.RunID, Trigger: intent.Trigger, Result: "unknown",
			Error:     "scheduler stopped after recording an occurrence but before starting it",
			StartedAt: intent.RecordedAt, FinishedAt: now,
		}
		if err := f.append(record); err != nil {
			return err
		}
	}
	state.Intent = nil
	return writeJSON(f.statePath(id), state)
}

func readJSON(path string, dst any) error {
	file, err := openNoFollow(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	body, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func boolPtr(value bool) *bool { return &value }

func writeJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return replaceFile(path, func(w io.Writer) error { return json.NewEncoder(w).Encode(value) })
}

func (f files) updateState(id string, update func(*jobState) error) error {
	lock, err := f.stateLock(id, "state", true)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := f.state(id)
	if err != nil {
		return err
	}
	if err := update(&state); err != nil {
		return err
	}
	return writeJSON(f.statePath(id), state)
}

func (f files) setEnabled(id string, enabled bool) error {
	return f.updateState(id, func(state *jobState) error {
		if enabled && !state.enabled() {
			state.EnabledAt = time.Now().UTC()
		}
		state.Enabled = &enabled
		return nil
	})
}

func replaceFile(path string, write func(io.Writer) error) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".loop-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	writeErr := write(temp)
	if writeErr == nil {
		writeErr = temp.Sync()
	}
	if err := errors.Join(writeErr, temp.Close()); err != nil {
		return err
	}
	return renameReplace(temp.Name(), path)
}

type runRecord struct {
	JobID           string     `json:"job_id"`
	RunID           string     `json:"run_id,omitempty"`
	DurationMS      int64      `json:"duration_ms,omitempty"`
	Attempt         int        `json:"attempt,omitempty"`
	Interim         bool       `json:"interim,omitempty"`
	TimedOut        bool       `json:"timed_out,omitempty"`
	OutputExpired   bool       `json:"output_expired,omitempty"`
	Result          string     `json:"result,omitempty"`
	Missed          int        `json:"missed,omitempty"`
	FirstMissed     *time.Time `json:"first_missed_at,omitempty"`
	LastMissed      *time.Time `json:"last_missed_at,omitempty"`
	Trigger         string     `json:"trigger"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      time.Time  `json:"finished_at"`
	ExitStatus      int        `json:"exit_status"`
	Stdout          string     `json:"stdout"`
	Stderr          string     `json:"stderr"`
	StdoutTruncated bool       `json:"stdout_truncated,omitempty"`
	StderrTruncated bool       `json:"stderr_truncated,omitempty"`
	Interrupted     bool       `json:"interrupted,omitempty"`
	Error           string     `json:"error,omitempty"`
}

func (f files) logLock(id string) (*os.File, error) {
	return acquire(filepath.Join(f.logDir, "."+id+".lock"), true)
}

func (f files) logPath(id string) string {
	return filepath.Join(f.logDir, id+".jsonl")
}

func (f files) append(record runRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	lock, err := f.logLock(record.JobID)
	if err != nil {
		return err
	}
	defer lock.Close()

	log, err := openNoFollow(f.logPath(record.JobID), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	size, err := repairLogTail(log)
	if err != nil {
		return err
	}
	if _, err := log.Write(append(line, '\n')); err != nil {
		return errors.Join(err, log.Truncate(size))
	}
	return log.Sync()
}

// repairLogTail drops a partial final write, which has no newline terminator.
func repairLogTail(log *os.File) (int64, error) {
	end, err := log.Seek(0, io.SeekEnd)
	if err != nil || end == 0 {
		return end, err
	}

	var block [4096]byte
	for offset := end; offset > 0; {
		length := min(offset, int64(len(block)))
		offset -= length
		if _, err := log.ReadAt(block[:length], offset); err != nil {
			return 0, err
		}
		if index := bytes.LastIndexByte(block[:length], '\n'); index >= 0 {
			size := offset + int64(index+1)
			if size == end {
				return end, nil
			}
			return size, log.Truncate(size)
		}
	}
	return 0, log.Truncate(0)
}

var errNoPruning = errors.New("no expired records")

func (f files) prune(id string, cutoff time.Time) error {
	return f.pruneHistory(id, cutoff, cutoff)
}

func (f files) pruneHistory(id string, historyCutoff, outputCutoff time.Time) error {
	lock, err := f.logLock(id)
	if err != nil {
		return err
	}
	defer lock.Close()

	path := f.logPath(id)
	log, err := openNoFollow(path, os.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer log.Close()

	err = replaceFile(path, func(w io.Writer) error {
		reader := bufio.NewReader(log)
		removed := false
		for {
			line, err := reader.ReadBytes('\n')
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			var record runRecord
			if json.Unmarshal(line, &record) == nil && !record.FinishedAt.IsZero() {
				if record.FinishedAt.Before(historyCutoff) {
					removed = true
					continue
				}
				if !record.OutputExpired && (record.Stdout != "" || record.Stderr != "" || record.StdoutTruncated || record.StderrTruncated) && record.FinishedAt.Before(outputCutoff) {
					record.Stdout, record.Stderr, record.OutputExpired = "", "", true
					removed = true
					if err := json.NewEncoder(w).Encode(record); err != nil {
						return err
					}
					continue
				}
			}
			if _, err := w.Write(line); err != nil {
				return err
			}
		}
		if !removed {
			return errNoPruning
		}
		return nil
	})
	if errors.Is(err, errNoPruning) {
		return nil
	}
	return err
}
