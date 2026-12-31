package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

func shellQuote(word string) string { return "'" + strings.ReplaceAll(word, "'", "'\"'\"'") + "'" }

func (a application) addJob(args []string) error {
	index := slices.Index(args, "--")
	if index < 0 || index == len(args)-1 {
		return fmt.Errorf("%w: add requires a command after --", errUsage)
	}
	flags := commandFlags("add")
	every := flags.String("every", "", "elapsed interval")
	cron := flags.String("cron", "", "five-field expression")
	title := flags.String("name", "", "display name")
	notify := flags.String("notify", "", "notification condition")
	targets, err := options(flags, args[:index])
	if err != nil {
		return err
	}
	id, err := oneTarget(targets, "add")
	if err != nil || !jobID.MatchString(id) {
		return fmt.Errorf("%w: add requires a valid job ID", errUsage)
	}
	// One argument is a shell command line, as in loop add x -- "cd ~/site && make".
	// Several arguments are words, quoted so the job runs exactly what was typed.
	words := slices.Clone(args[index+1:])
	if len(words) > 1 {
		for i, word := range words {
			words[i] = shellQuote(word)
		}
	}
	name := *title
	if name == "" {
		name = id
	}
	j := job{ID: id, Name: name, Run: strings.Join(words, " "), Every: *every, Cron: *cron, Notify: *notify != "", NotifyCondition: *notify}
	if err := j.validateFields(); err != nil {
		return err
	}
	if _, err := j.timing(a.settings.zone, true); err != nil {
		return err
	}
	if !j.Notify {
		j.NotifyCondition = "" // validation filled in the default; keep the file minimal
	}
	lock, err := a.catalogLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.createJob(j); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, a.jobPath(id))
	if j.Every != "" || j.Cron != "" {
		if err := a.next(id, "", 3, time.Now()); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Test it with loop once %s. Scheduled runs start after loop schedule enable %s.\n", id, id)
	}
	return nil
}

func (a application) catalogLock() (*os.File, error) {
	return acquire(filepath.Join(a.files.stateDir, "catalog.lock"), true)
}
func (a application) jobPath(id string) string { return filepath.Join(a.root, "loops", id+".yaml") }

func (a application) createJob(j job) error {
	path := a.jobPath(j.ID)
	entries, err := a.catalog()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.err == nil && entry.job.ID == j.ID {
			return fmt.Errorf("job ID %s already exists in %s: %w", j.ID, entry.name, os.ErrExist)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	encoder := yaml.NewEncoder(temp)
	encoder.SetIndent(2)
	err = encoder.Encode(j)
	if err == nil {
		err = temp.Sync()
	}
	if err := errors.Join(err, temp.Close()); err != nil {
		return err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("job %s already exists: %w", j.ID, err)
		}
		return err
	}
	return nil
}

func (a application) editJob(ctx context.Context, target string) error {
	j, err := loadJob(a.root, target)
	if err != nil {
		return err
	}
	dir := filepath.Join(a.root, "loops")
	path := filepath.Join(dir, j.source)
	f, err := os.OpenInRoot(a.root, filepath.Join("loops", j.source))
	if err != nil {
		return err
	}
	original, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		return err
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	temp, err := os.CreateTemp(dir, ".edit-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(original)
	if err := errors.Join(err, temp.Close()); err != nil {
		return err
	}
	prefix := ""
	for {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exec "+editor+" \"$1\"", "loop edit", temp.Name())
		cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		body, err := os.ReadFile(temp.Name())
		if err != nil {
			return err
		}
		body = bytes.TrimPrefix(body, []byte(prefix))
		var edited job
		err = decodeYAML(bytes.NewReader(body), path, &edited)
		if err == nil {
			err = edited.validate(path)
		}
		if err == nil && edited.ID != j.ID {
			err = errors.New("editing cannot change a job ID")
		}
		if err == nil {
			_, err = edited.timing(a.settings.zone, true)
		}
		if err != nil {
			fmt.Fprintln(a.stderr, err)
			if a.confirm("Reopen the editor to fix it?") != nil {
				return fmt.Errorf("edit discarded; %s is unchanged", path)
			}
			prefix = "# Loop validation: " + strings.ReplaceAll(err.Error(), "\n", "\n# ") + "\n"
			if err := replaceFile(temp.Name(), func(w io.Writer) error {
				_, err := w.Write(append([]byte(prefix), body...))
				return err
			}); err != nil {
				return err
			}
			continue
		}
		lock, err := a.catalogLock()
		if err != nil {
			return err
		}
		defer lock.Close()
		current, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, original) {
			return errors.New("the live job changed while editing; reopen it before saving")
		}
		return replaceFile(path, func(w io.Writer) error { _, err := w.Write(body); return err })
	}
}

func (a application) removeJob(target string, purge, interactive bool) error {
	j, err := loadJob(a.root, target)
	if err != nil {
		return err
	}
	if interactive {
		message := fmt.Sprintf("Remove job %s?", j.ID)
		if purge {
			message = fmt.Sprintf("Remove job %s and its run history?", j.ID)
		}
		if err := a.confirm(message); err != nil {
			return err
		}
	}
	catalog, err := a.catalogLock()
	if err != nil {
		return err
	}
	defer catalog.Close()
	lock, err := a.files.stateLock(j.ID, "run", false)
	if err != nil {
		return fmt.Errorf("remove %s: %w", j.ID, err)
	}
	defer lock.Close()
	stateLock, err := a.files.stateLock(j.ID, "state", true)
	if err != nil {
		return err
	}
	defer stateLock.Close()
	current, err := loadJob(a.root, j.source)
	if err != nil {
		return err
	}
	if current.ID != j.ID {
		return errors.New("job definition changed; review it and retry")
	}
	if err := os.Remove(filepath.Join(a.root, "loops", j.source)); err != nil {
		return err
	}
	if err := removeIfExists(a.files.statePath(j.ID)); err != nil {
		return err
	}
	if purge {
		logLock, err := a.files.logLock(j.ID)
		if err != nil {
			return err
		}
		defer logLock.Close()
		if err := removeIfExists(a.files.logPath(j.ID)); err != nil {
			return err
		}
	}
	fmt.Fprintf(a.stdout, "Removed %s\n", j.ID)
	return nil
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (a application) listJobs(idsOnly bool) error {
	jobs, err := a.catalog()
	if err != nil {
		return err
	}
	t := table{style: a.out}
	if !idsOnly {
		t.header("JOB", "SCHEDULE", "DESCRIPTION")
	}
	seen := map[string]bool{}
	var issues []error
	for _, entry := range jobs {
		if entry.err != nil {
			if !idsOnly {
				issues = append(issues, fmt.Errorf("%s: %w", entry.name, entry.err))
			}
			continue
		}
		j := entry.job
		if idsOnly {
			if !seen[j.ID] {
				key := entry.name
				if j.ID+".yaml" == entry.name {
					key = j.ID
				}
				fmt.Fprintln(a.stdout, key)
				seen[j.ID] = true
			}
			continue
		}
		s, err := j.timing(a.settings.zone, true)
		if err != nil {
			issues = append(issues, fmt.Errorf("%s: %w", entry.name, err))
			continue
		}
		desc := "-"
		if j.Cron != "" || j.Every != "" || len(j.On) != 0 {
			desc = s.describe(j)
		}
		t.row(t.paint(j.ID, a.out.bold), t.paint(desc, dash(a.out)), t.paint(strings.Join(strings.Fields(j.Description), " "), a.out.dim))
	}
	if !idsOnly {
		err = t.write(a.stdout)
	}
	return errors.Join(err, errors.Join(issues...))
}
