package loop

import (
	"errors"
	"fmt"
	"strconv"
)

func (a application) listSchedules() error {
	entries, err := a.catalog()
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		_, err := fmt.Fprintln(a.stdout, "No enabled schedules.")
		return err
	}
	_, zone, err := loadConfig(a.root)
	if err != nil {
		return err
	}

	t := table{style: a.out}
	listed := false
	var problems []error
	for _, entry := range entries {
		name, j := entry.name, entry.job
		if entry.err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, entry.err))
			continue
		}
		if j.Every == "" && j.Cron == "" && len(j.On) == 0 {
			continue
		}
		enabled, err := a.files.enabled(j.ID)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if !enabled {
			continue
		}
		timing, err := j.timing(zone, false)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}

		if !listed {
			t.header("JOB", "SCHEDULE")
			listed = true
		}
		label := j.ID
		if name != j.ID+".yaml" {
			label += " (" + strconv.Quote(name) + ")"
		}
		t.row(t.paint(label, a.out.bold), timing.describe(j))
	}
	if !listed && len(problems) == 0 {
		_, err := fmt.Fprintln(a.stdout, "No enabled schedules.")
		return err
	}
	return errors.Join(t.write(a.stdout), errors.Join(problems...))
}
