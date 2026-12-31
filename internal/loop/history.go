package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

func (r runRecord) id() string {
	if r.RunID != "" {
		return r.RunID
	}
	return r.StartedAt.UTC().Format("20060102T150405.000000000Z")
}

func (r runRecord) duration() time.Duration {
	if r.DurationMS != 0 {
		return time.Duration(r.DurationMS) * time.Millisecond
	}
	return r.FinishedAt.Sub(r.StartedAt)
}

func (r runRecord) result() string {
	switch {
	case r.Result != "":
		return r.Result
	case r.Interrupted:
		return "interrupted"
	case r.TimedOut:
		return "timeout"
	case r.ExitStatus != 0 || r.Error != "":
		return "failed"
	default:
		return "ok"
	}
}

func (r runRecord) failed() bool {
	result := r.result()
	return result == "failed" || result == "timeout" || result == "interrupted" || result == "unknown"
}

// Walk complete JSONL records from the end. Taking the initial length makes a
// concurrent append visible on the next read, while atomic pruning keeps this
// reader on the original file.
func (f files) recent(id string, visit func(runRecord) bool) error {
	log, err := os.OpenFile(f.logPath(id), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer log.Close()
	info, err := log.Stat()
	if err != nil {
		return err
	}
	var tail []byte
	complete := false
	for offset := info.Size(); offset > 0; {
		size := min(offset, 16<<10)
		offset -= size
		data := make([]byte, size, int(size)+len(tail))
		if _, err := log.ReadAt(data, offset); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		data = append(data, tail...)
		for {
			index := bytes.LastIndexByte(data, '\n')
			if index < 0 {
				break
			}
			if complete {
				var record runRecord
				if err := json.Unmarshal(data[index+1:], &record); err != nil {
					return fmt.Errorf("%s history: %w", id, err)
				}
				if !visit(record) {
					return nil
				}
			}
			complete = true
			data = data[:index]
		}
		tail = data
	}
	if complete && len(tail) != 0 {
		var record runRecord
		if err := json.Unmarshal(tail, &record); err != nil {
			return fmt.Errorf("%s history: %w", id, err)
		}
		visit(record)
	}
	return nil
}

func (f files) history(id string, count int, failed bool, until string) ([]runRecord, error) {
	var out []runRecord
	err := f.recent(id, func(r runRecord) bool {
		if r.id() == until {
			return false
		}
		if !failed || r.failed() {
			out = append(out, r)
		}
		return len(out) < count
	})
	return out, err
}

func (a application) logs(ctx context.Context, id string, count int, failed, last, follow bool, runID string) error {
	if id == "daemon" {
		if follow || last || runID != "" || failed {
			return fmt.Errorf("%w: use loop logs daemon", errUsage)
		}
		path := filepath.Join(a.files.logDir, "daemon.log")
		found := false
		for _, name := range []string{path + ".1", path} { // oldest first
			f, err := os.Open(name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			found = true
			_, err = io.Copy(a.stdout, f)
			f.Close()
			if err != nil {
				return err
			}
		}
		if !found {
			fmt.Fprintln(a.stdout, "No daemon log yet. Start it with loop daemon or loop service install.")
		}
		return nil
	}
	if !jobID.MatchString(id) {
		return fmt.Errorf("%w: invalid job ID %q", errUsage, id)
	}
	if last || runID != "" {
		var match runRecord
		if err := a.files.recent(id, func(r runRecord) bool {
			if runID == "" || r.id() == runID || shortRunID(r.id()) == runID {
				match = r
				return false
			}
			return true
		}); err != nil {
			return err
		}
		if match.JobID == "" {
			if runID != "" {
				return fmt.Errorf("%s has no run %s; loop logs %s lists its runs", id, runID, id)
			}
			if _, err := loadJob(a.root, id); err != nil {
				return err
			}
			return fmt.Errorf("%s has not run yet; run it now with loop once %s", id, id)
		}
		return a.printOutput(match)
	}
	records, err := a.files.history(id, count, failed, "")
	if err != nil {
		return err
	}
	if len(records) == 0 && !follow {
		if _, err := loadJob(a.root, id); err != nil {
			return err
		}
		if failed {
			fmt.Fprintf(a.stdout, "No failed runs for %s.\n", id)
		} else {
			fmt.Fprintf(a.stdout, "%s has not run yet. Run it now with %s.\n", id, a.out.bold("loop once "+id))
		}
		return nil
	}
	a.printHistory(records)
	if !follow {
		fmt.Fprintf(a.stdout, "\n%s\n", a.out.dim(fmt.Sprintf("Output: loop logs %s --last, or --run <run> for an earlier one.", id)))
		return nil
	}
	marker := ""
	if len(records) > 0 {
		marker = records[0].id()
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			records, err := a.files.history(id, max(count, 512), failed, marker)
			if err != nil {
				return err
			}
			if len(records) > 0 {
				marker = records[0].id()
				a.printHistory(records)
			}
		}
	}
}

func (a application) printHistory(records []runRecord) {
	if len(records) == 0 {
		return
	}
	t := table{style: a.out}
	t.header("RUN", "START", "TRIGGER", "DURATION", "RESULT", "EXIT")
	reversed := slices.Clone(records)
	slices.Reverse(reversed)
	for _, r := range reversed {
		result := r.result()
		if r.Missed > 0 {
			result = fmt.Sprintf("%s (%d)", result, r.Missed)
		}
		t.row(t.paint(shortRunID(r.id()), a.out.dim), r.StartedAt.Local().Format(time.RFC3339), r.Trigger, r.duration().Round(time.Millisecond), t.paint(result, a.out.result), r.ExitStatus)
	}
	t.write(a.stdout)
}

func (a application) printOutput(r runRecord) error {
	fmt.Fprintf(a.stdout, "%s  %s  exit %d  %s\n", a.out.dim(shortRunID(r.id())), a.out.result(r.result()), r.ExitStatus, a.out.dim(r.StartedAt.Local().Format("Jan 02 15:04:05")+" · "+r.duration().Round(time.Millisecond).String()))
	if r.Error != "" {
		fmt.Fprintln(a.stdout, r.Error)
	}
	if r.OutputExpired {
		_, err := fmt.Fprintln(a.stdout, "Output expired.")
		return err
	}
	for _, stream := range []struct {
		name, body string
		truncated  bool
	}{
		{"stdout", r.Stdout, r.StdoutTruncated}, {"stderr", r.Stderr, r.StderrTruncated},
	} {
		header := a.out.bold(stream.name)
		if stream.truncated {
			header += a.out.dim(" (truncated at 64 KiB)")
		}
		body := strings.TrimRight(stream.body, "\n")
		if body == "" {
			body = a.out.dim("(empty)")
		}
		if _, err := fmt.Fprintf(a.stdout, "\n%s\n%s\n", header, body); err != nil {
			return err
		}
	}
	return nil
}

// shortRunID is the random tail of a run ID, such as fal2ur, which is enough
// to tell a job's runs apart. loop logs --run accepts either form.
func shortRunID(id string) string {
	if i := strings.LastIndexByte(id, '-'); i >= 0 && i < len(id)-1 {
		return id[i+1:]
	}
	return id
}
