package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type jobStatus struct {
	ID         string      `json:"id"`
	Definition string      `json:"definition"`
	Timezone   string      `json:"timezone,omitempty"`
	Schedule   string      `json:"schedule,omitempty"`
	State      string      `json:"state"`
	Enabled    bool        `json:"enabled"`
	Runner     *runnerInfo `json:"runner,omitempty"`
	Last       []runRecord `json:"recent_runs,omitempty"`
	Error      string      `json:"error,omitempty"`
}

func (a application) daemonStatus() (daemonInfo, bool, error) {
	var info daemonInfo
	held, err := a.files.lockHeld(filepath.Join(a.files.stateDir, "daemon.lock"))
	if err != nil {
		return info, false, err
	}
	err = readJSON(a.daemonPath(), &info)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return info, held, err
}

func (a application) status(target string, jsonOutput bool) (int, error) {
	daemon, running, err := a.daemonStatus()
	if err != nil {
		return 1, err
	}
	entries, err := a.catalog()
	if err != nil {
		return 1, err
	}
	deps := dependencyErrors(entries)
	// Two files that declare one ID would share logs, locks, and state.
	definedIn := make(map[string][]string)
	for _, entry := range entries {
		if entry.err == nil {
			definedIn[entry.job.ID] = append(definedIn[entry.job.ID], entry.name)
		}
	}
	if target != "" {
		j, loadErr := loadJob(a.root, target)
		name := target
		if jobID.MatchString(target) {
			name += ".yaml"
		}
		saved, found := slices.BinarySearchFunc(entries, filepath.Base(name), func(entry catalogEntry, name string) int { return strings.Compare(entry.name, name) })
		if loadErr != nil {
			if !found || (name != filepath.Base(name) && filepath.Dir(name) != filepath.Join(a.root, "loops")) {
				return 1, loadErr
			}
			entries = []catalogEntry{{name: entries[saved].name, err: loadErr}}
		} else {
			entries = []catalogEntry{{name: filepath.Base(name), job: j}}
		}
	}
	code := 0
	rows := make([]jobStatus, 0, len(entries))
	for _, entry := range entries {
		j := entry.job
		row := jobStatus{ID: j.ID, Definition: filepath.Join(a.root, "loops", entry.name)}
		if row.ID == "" {
			row.ID = entry.name
		}
		if entry.err != nil {
			row.State, row.Error = "invalid", entry.err.Error()
		} else if depErr := deps[entry.name]; depErr != "" {
			row.State, row.Error = "invalid", depErr
		} else if err := a.inspectJob(j, &row, target != ""); err != nil {
			row.State, row.Error = "invalid", err.Error()
		} else if err := a.checkRunnable(j, entry.name, definedIn[j.ID]); err != nil {
			row.State, row.Error = "invalid", err.Error()
		} else if problem := daemon.Problems[entry.name]; running && problem != "" {
			row.Error = problem
		}
		if row.State == "invalid" || row.Error != "" ||
			row.Enabled && row.State != "on demand" && (row.Runner == nil || a.lastRunFailed(row.ID)) {
			code = 1
		}
		rows = append(rows, row)
	}
	serviceWarning := a.staleService()
	if serviceWarning != "" {
		code = 1
	}
	invalid := 0
	for _, row := range rows {
		if row.State == "invalid" {
			invalid++
		}
	}
	if jsonOutput {
		return code, json.NewEncoder(a.stdout).Encode(struct {
			Daemon  daemonInfo  `json:"daemon"`
			Running bool        `json:"daemon_running"`
			Warning string      `json:"service_warning,omitempty"`
			Checked int         `json:"checked"`
			Invalid int         `json:"invalid"`
			Jobs    []jobStatus `json:"jobs"`
		}{daemon, running, serviceWarning, len(rows), invalid, rows})
	}

	label := a.out.dim("daemon   ")
	if running && !daemon.Heartbeat.IsZero() {
		fmt.Fprintf(a.stdout, "%s%s  pid %d  up %s  heartbeat %s ago\n", label, a.out.result("running"), daemon.PID, time.Since(daemon.Started).Round(time.Second), time.Since(daemon.Heartbeat).Round(time.Second))
	} else if running {
		fmt.Fprintln(a.stdout, label+a.out.result("starting"))
	} else {
		fmt.Fprintln(a.stdout, label+a.out.result("stopped"))
	}
	if serviceWarning != "" {
		fmt.Fprintln(a.stdout, a.out.yellow(serviceWarning))
	}
	if len(rows) == 0 {
		fmt.Fprintln(a.stdout, "No jobs.")
		return code, nil
	}
	fmt.Fprintln(a.stdout)
	t := table{style: a.out}
	t.header("JOB", "SCHEDULE", "STATE", "LAST RUN", "RESULT", "NEXT")
	now := time.Now()
	for _, row := range rows {
		last, result, next := "-", "-", "-"
		if len(row.Last) > 0 {
			r := row.Last[0]
			last = r.StartedAt.Local().Format("Jan 02 15:04") + " (" + ago(r.StartedAt, now) + ")"
			result = r.result()
			if r.ExitStatus != 0 {
				result += fmt.Sprintf(" %d", r.ExitStatus)
			}
		}
		if row.Enabled && row.Runner != nil && !row.Runner.Next.IsZero() {
			next = row.Runner.Next.Local().Format("Jan 02 15:04 MST") + " (" + in(row.Runner.Next, now) + ")"
		}
		state := row.State
		if state == "on demand" { // the schedule column already says so
			state = "-"
		}
		t.row(t.paint(row.ID, a.out.bold), row.Schedule, t.paint(state, a.out.result), t.paint(last, dash(a.out)), t.paint(result, a.out.result), t.paint(next, dash(a.out)))
	}
	if err := t.write(a.stdout); err != nil {
		return 1, err
	}
	if !running && slices.ContainsFunc(rows, func(r jobStatus) bool { return r.State == "no runner" }) {
		fmt.Fprintf(a.stdout, "\n%s Enabled jobs only run while a runner is active.\n  Run %s to run them in the background, or %s to run one in the foreground.\n",
			a.out.yellow("No runner is active."), a.out.bold("loop service enable"), a.out.bold("loop run <job>"))
	}
	for _, row := range rows {
		if row.Error != "" { // name the file, since two files can share an ID
			fmt.Fprintf(a.stdout, "%s %s\n", a.out.red(filepath.Base(row.Definition)+":"), row.Error)
		}
	}
	if target == "" {
		dir := filepath.Join(a.root, "loops")
		noun := "job files"
		if len(rows) == 1 {
			noun = "job file"
		}
		if invalid == 0 {
			fmt.Fprintf(a.stdout, "\nChecked %d %s in %s: %s\n", len(rows), noun, dir, a.out.green("all valid."))
		} else {
			fmt.Fprintf(a.stdout, "\nChecked %d %s in %s: %s\n", len(rows), noun, dir, a.out.red(fmt.Sprintf("%d with problems.", invalid)))
		}
	}
	if target != "" {
		row := rows[0]
		fmt.Fprintf(a.stdout, "\n%s\nTimezone %s\n", row.Definition, row.Timezone)
		if row.Runner != nil {
			fmt.Fprintf(a.stdout, "Runner %s (PID %d)\n", row.Runner.Owner, row.Runner.PID)
		}
		a.printHistory(row.Last)
	}
	return code, nil
}

// checkRunnable finds problems in a job that parses cleanly but would fail
// when it runs: a duplicate ID, a cron expression that never matches, a shell
// that cannot be found, or a working directory that does not exist.
func (a application) checkRunnable(j job, name string, files []string) error {
	for _, other := range files {
		if other != name {
			return fmt.Errorf("job ID %s is also defined in %s", j.ID, other)
		}
	}
	if j.Cron != "" {
		spec, err := j.timing(a.settings.zone, false)
		if err != nil {
			return err
		}
		if spec.first(time.Now()).IsZero() {
			return fmt.Errorf("cron %q never matches a date", j.Cron)
		}
	}
	e, err := a.environment(j)
	if err != nil {
		return err
	}
	shell, err := e.shellPath()
	if err != nil {
		return err
	}
	if info, err := os.Stat(shell); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("shell %s is not an executable file", shell)
	}
	info, err := os.Stat(e.dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("workdir %s does not exist", e.dir)
	case err != nil:
		return fmt.Errorf("workdir: %w", err)
	case !info.IsDir():
		return fmt.Errorf("workdir %s is not a directory", e.dir)
	}
	return nil
}

// lastRunFailed reports whether the most recent completed run failed. Missed
// and skipped occurrences and attempts awaiting a retry are not completed runs,
// and a job that has not run yet has not failed.
func (a application) lastRunFailed(id string) bool {
	failed := false
	err := a.files.recent(id, func(r runRecord) bool {
		if r.Interim || r.Result == "missed" || r.Result == "skipped" {
			return true
		}
		failed = r.failed()
		return false
	})
	return failed || err != nil
}

func (a application) inspectJob(j job, row *jobStatus, verbose bool) error {
	spec, err := j.timing(a.settings.zone, true)
	if err != nil {
		return err
	}
	row.Timezone = spec.timezone.String()
	row.Schedule = spec.describe(j)
	row.Enabled, err = a.jobEnabled(j)
	if err != nil {
		return err
	}
	runner, held, err := a.files.runner(j.ID)
	if err != nil {
		return err
	}
	if held {
		if runner.Active && !runner.Next.IsZero() && (spec.interval > 0 || spec.cron != nil) {
			runner.Next = spec.next(runner.Next, time.Now())
		}
		row.Runner = &runner
	}
	busy, err := a.files.lockHeld(filepath.Join(a.files.stateDir, j.ID+".run.lock"))
	if err != nil {
		return err
	}
	switch {
	case busy:
		row.State = "running"
	case !j.hasTrigger():
		row.State = "on demand" // no schedule, so enablement does not apply
	case !row.Enabled:
		row.State = "disabled"
	case !held:
		row.State = "no runner"
	default:
		row.State = "enabled"
	}
	count := 1
	if verbose {
		count = 5
	}
	row.Last, err = a.files.history(j.ID, count, false, "")
	for i := range row.Last {
		row.Last[i].Stdout, row.Last[i].Stderr = "", ""
	}
	return err
}

func (a application) next(target, timezone string, count int, now time.Time) error {
	j := job{}
	raw := strings.HasPrefix(target, "every ") || len(strings.Fields(target)) == 5
	if raw {
		if value, interval := strings.CutPrefix(target, "every "); interval {
			j.Every = value
		} else {
			j.Cron = target
		}
	} else {
		var err error
		j, err = loadJob(a.root, target)
		if err != nil {
			return err
		}
	}
	if timezone != "" {
		j.Timezone = timezone
	}
	if !j.hasTrigger() {
		return fmt.Errorf("%s runs on demand only, so it has no schedule to preview; add every: or cron: with loop edit %s", j.ID, j.ID)
	}
	spec, err := j.timing(a.settings.zone, false)
	if err != nil {
		return err
	}
	if spec.interval == 0 && spec.cron == nil {
		if len(j.On) > 0 {
			return fmt.Errorf("%s runs on events (%s), so it has no predictable run time", j.ID, strings.Join(j.On, ", "))
		}
		return fmt.Errorf("%s runs after dependencies (%s), so it has no predictable run time", j.ID, strings.Join(j.Needs, ", "))
	}
	next := spec.first(now)
	if spec.interval > 0 {
		var held bool
		if !raw {
			runner, active, err := a.files.runner(j.ID)
			if err != nil {
				return err
			}
			if active && !runner.Next.IsZero() {
				held = true
				next = runner.Next
				if next.Before(now) {
					next = spec.next(next, now)
				}
			}
		}
		if !held {
			fmt.Fprintln(a.stdout, a.out.dim("Starting from now; intervals count from the last run."))
		}
	}
	fmt.Fprintln(a.stdout, a.out.dim("Timezone"), spec.timezone)
	_, previousOffset := now.In(spec.timezone).Zone()
	for range count {
		if next.IsZero() {
			return errors.New("schedule has no upcoming occurrence")
		}
		local := next.In(spec.timezone)
		_, offset := local.Zone()
		note := ""
		if offset != previousOffset {
			note = " (UTC offset changed)"
		}
		fmt.Fprintf(a.stdout, "%s%s\n", local.Format("Mon 2006-01-02 15:04:05 MST"), note)
		previousOffset = offset
		next = spec.next(next, next)
	}
	return nil
}
