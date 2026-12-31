package loop

import (
	"errors"
	"fmt"
	"strconv"
	"text/tabwriter"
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

	table := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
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
			fmt.Fprintln(table, "JOB\tSCHEDULE")
			listed = true
		}
		label := j.ID
		if name != j.ID+".yaml" {
			label += " (" + strconv.Quote(name) + ")"
		}
		fmt.Fprintf(table, "%s\t%s\n", label, timing.describe(j))
	}
	if !listed && len(problems) == 0 {
		_, err := fmt.Fprintln(a.stdout, "No enabled schedules.")
		return err
	}
	return errors.Join(table.Flush(), errors.Join(problems...))
}
