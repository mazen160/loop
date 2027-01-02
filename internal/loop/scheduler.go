package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type runnerInfo struct {
	PID     int       `json:"pid"`
	Owner   string    `json:"owner"`
	Started time.Time `json:"started"`
	Next    time.Time `json:"next,omitzero"`
	Active  bool      `json:"active"`
}

func (f files) runnerPath(id string) string { return filepath.Join(f.stateDir, id+".runner.json") }

func (f files) lockHeld(path string) (bool, error) {
	probe, err := openNoFollow(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer probe.Close()
	locked, err := tryLockFile(probe)
	if err != nil {
		return false, err
	}
	return !locked, nil
}

func (f files) runner(id string) (runnerInfo, bool, error) {
	var runner runnerInfo
	held, err := f.lockHeld(filepath.Join(f.stateDir, id+".scheduler.lock"))
	if err != nil || !held {
		return runner, held, err
	}
	if err := readJSON(f.runnerPath(id), &runner); err != nil && !errors.Is(err, os.ErrNotExist) {
		return runner, held, err
	}
	return runner, held, nil
}

func (a application) schedule(ctx context.Context, j job, spec timing, retention time.Duration) error {
	if a.settings.outputRetention == 0 {
		a.settings.outputRetention = retention
	}
	return a.scheduleJob(ctx, ctx, nil, nil, j, spec)
}

func (a application) scheduleJob(ctx, stopCtx context.Context, stop <-chan struct{}, events <-chan string, j job, spec timing) error {
	if stopCtx == nil {
		stopCtx = ctx
	}
	lock, err := a.files.stateLock(j.ID, "scheduler", false)
	if errors.Is(err, errBusy) {
		return fmt.Errorf("%s already has a foreground scheduler or daemon runner: %w", j.ID, errBusy)
	}
	if err != nil {
		return err
	}
	defer lock.Close()

	runner := runnerInfo{PID: os.Getpid(), Owner: "foreground", Started: time.Now().UTC()}
	if a.supervising {
		runner.Owner = "daemon"
	}
	runnerPath := a.files.runnerPath(j.ID)
	defer os.Remove(runnerPath)
	save := func() {
		if err := writeJSON(runnerPath, runner); err != nil {
			a.report(err)
		}
	}
	if a.interactive && !a.supervising {
		fmt.Fprintf(a.stderr, "\n  %s (%s)\n  %s   |   Ctrl+C to stop\n\n", j.Name, j.ID, spec.describe(j))
	}

	if runLock, err := a.files.stateLock(j.ID, "run", false); err == nil {
		if err := a.files.recoverPending(j.ID); err != nil && !errors.Is(err, errBusy) {
			a.report(err)
		}
		if err := a.files.recoverIntent(j.ID); err != nil {
			a.report(err)
		}
		runLock.Close()
	} else if !errors.Is(err, errBusy) {
		return err
	}
	a.prune(j.ID)
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()

	signature := spec.describe(j)
	periodic := spec.interval != 0 || spec.cron != nil
	state, err := a.files.state(j.ID)
	if err != nil {
		return err
	}
	if periodic {
		now := time.Now()
		if state.Schedule == signature && !state.LastScheduledAt.IsZero() {
			runner.Next = spec.next(state.LastScheduledAt, now)
			enabled, enabledErr := a.syncJobEnabled(j)
			if enabledErr != nil {
				return enabledErr
			}
			if enabled {
				ran, err := a.handleGapWithStop(ctx, stopCtx, j, spec, signature, state.LastScheduledAt, now, "missed")
				if err != nil {
					a.report(err)
				}
				if ran {
					runner.Next = spec.next(now, time.Now())
				}
			}
		} else {
			runner.Next = spec.first(now)
		}
		if runner.Next.IsZero() {
			return fmt.Errorf("%s: cron has no upcoming occurrence", j.ID)
		}
	}
	save()

	attempt := func(trigger string) {
		runner.Active = true
		save()
		code, err := a.runAttemptWithStop(ctx, stopCtx, j, trigger, true)
		runner.Active = false
		if err != nil {
			a.report(err)
		} else if code != 0 && ctx.Err() == nil {
			a.report(fmt.Errorf("%s exited with status %d", j.ID, code))
		}
		if code == 0 && err == nil && ctx.Err() == nil && a.onSuccess != nil {
			a.onSuccess(j.ID)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-stop:
			return nil
		default:
		}
		var clock <-chan time.Time
		var timer *time.Timer
		if !runner.Next.IsZero() {
			timer = time.NewTimer(untilDue(runner.Next, time.Now()))
			clock = timer.C
		}
		select {
		case <-ctx.Done():
		case <-stop:
		case <-prune.C:
			a.prune(j.ID)
		case event, open := <-events:
			if !open {
				events = nil
				break
			}
			now := time.Now()
			if event == "wake" && periodic && runner.Next.Round(0).Before(now.Round(0)) {
				runner.Next = a.resumeAfterGap(ctx, stopCtx, j, spec, signature, runner.Next, now)
			}
			if event == "needs" {
				if a.needsReady(j) {
					attempt("needs")
				}
			} else if slices.Contains(j.On, event) {
				attempt(event)
			}
		case <-clock:
			select {
			case <-ctx.Done():
			case <-stop:
			default:
				due := runner.Next
				now := time.Now()
				if untilDue(due, now) > 0 {
					break
				}
				if now.Round(0).Sub(due.Round(0)) > 30*time.Second {
					runner.Next = a.resumeAfterGap(ctx, stopCtx, j, spec, signature, due, now)
					break
				}
				if err := a.files.recordIntent(j.ID, signature, due, "schedule"); err != nil {
					a.report(err)
				} else {
					if a.needsReady(j) {
						attempt("schedule")
					} else {
						now := time.Now().UTC()
						if err := a.files.append(runRecord{JobID: j.ID, RunID: newRunID(now), Trigger: "schedule", Result: "skipped", Error: "needs not satisfied", StartedAt: now, FinishedAt: now}); err != nil {
							a.report(err)
						}
					}
					if err := a.files.clearIntent(j.ID); err != nil {
						a.report(err)
					}
					if ctx.Err() == nil {
						if _, err := a.handleGapWithStop(ctx, stopCtx, j, spec, signature, due, time.Now(), "skipped"); err != nil {
							a.report(err)
						}
					}
				}
				runner.Next = spec.next(due, time.Now())
			}
		}
		if timer != nil {
			timer.Stop()
		}
		save()
	}
}

const maxMissedOccurrences = 10000

// recheckEvery bounds each timer. Timers follow the monotonic clock, which
// stops while the machine sleeps, so one long timer can fire well after its
// wall-clock due time. Waking regularly keeps a run due after sleep on time.
var recheckEvery = time.Minute

// untilDue measures the wait in wall-clock time, capped at recheckEvery.
func untilDue(due, now time.Time) time.Duration {
	return min(due.Round(0).Sub(now.Round(0)), recheckEvery)
}

func (a application) resumeAfterGap(ctx, stopCtx context.Context, j job, spec timing, signature string, due, now time.Time) time.Time {
	previous := due.Add(-time.Nanosecond)
	if spec.interval != 0 {
		previous = due.Add(-spec.interval)
	}
	if _, err := a.handleGapWithStop(ctx, stopCtx, j, spec, signature, previous, now, "missed"); err != nil {
		a.report(err)
	}
	return spec.next(previous, time.Now())
}

func (a application) recordCursor(id, signature string, at time.Time) error {
	return a.files.updateState(id, func(state *jobState) error {
		state.LastScheduledAt, state.Schedule = at.UTC(), signature
		return nil
	})
}

func missedOccurrences(spec timing, after, before time.Time) (int, time.Time, time.Time) {
	if !after.Before(before) {
		return 0, time.Time{}, time.Time{}
	}
	first := spec.next(after, after)
	if first.IsZero() || !first.Before(before) {
		return 0, time.Time{}, time.Time{}
	}
	if spec.interval > 0 {
		steps := (before.Sub(first) - 1) / spec.interval
		return int(steps) + 1, first, first.Add(steps * spec.interval)
	}
	count, last := 0, time.Time{}
	for next := first; !next.IsZero() && next.Before(before); {
		count, last = count+1, next
		if count >= maxMissedOccurrences {
			// Bound work on very long gaps; move the cursor near the gap end so
			// subsequent passes do not rescan millions of occurrences.
			last = before.Add(-time.Nanosecond)
			break
		}
		next = spec.next(next, next)
	}
	return count, first, last
}

func (a application) handleGap(ctx context.Context, j job, spec timing, signature string, after, before time.Time, result string) (bool, error) {
	return a.handleGapWithStop(ctx, ctx, j, spec, signature, after, before, result)
}

func (a application) handleGapWithStop(ctx, stopCtx context.Context, j job, spec timing, signature string, after, before time.Time, result string) (bool, error) {
	state, err := a.files.state(j.ID)
	if err != nil {
		return false, err
	}
	if state.EnabledAt.After(after) {
		if spec.interval > 0 {
			after = spec.next(after, state.EnabledAt).Add(-spec.interval)
		} else {
			after = state.EnabledAt
		}
	}
	count, first, last := missedOccurrences(spec, after, before)
	if count == 0 {
		return false, nil
	}
	if err := a.recordCursor(j.ID, signature, last); err != nil {
		return false, err
	}
	if enabled, err := a.jobEnabled(j); err != nil || !enabled {
		return false, err
	}
	now := time.Now().UTC()
	first, last = first.UTC(), last.UTC()
	if err := a.files.append(runRecord{JobID: j.ID, RunID: newRunID(now), Trigger: "schedule", Result: result, StartedAt: now, FinishedAt: now, Missed: count, FirstMissed: &first, LastMissed: &last}); err != nil {
		return false, err
	}
	if result == "missed" && j.CatchUp {
		_, err := a.runAttemptWithStop(ctx, stopCtx, j, "catch-up", true)
		return true, err
	}
	return false, nil
}

func (a application) prune(id string) {
	output, history := a.settings.outputRetention, a.settings.historyRetention
	if output == 0 {
		output = 24 * time.Hour
	}
	if history == 0 {
		history = 90 * 24 * time.Hour
	}
	now := time.Now()
	if err := a.files.pruneHistory(id, now.Add(-history), now.Add(-output)); err != nil {
		a.report(fmt.Errorf("prune %s history: %w", id, err))
	}
}
