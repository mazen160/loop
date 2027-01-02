package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

func shellQuote(word string) string { return "'" + strings.ReplaceAll(word, "'", "'\"'\"'") + "'" }

// shellWord quotes a word only when the shell would otherwise change it, so
// loop add x -- echo hi stores run: echo hi.
func shellWord(word string) string {
	if word != "" && plainWord.MatchString(word) {
		return word
	}
	return shellQuote(word)
}

// existsError reads as its message alone and still matches os.ErrExist.
type existsError string

func (e existsError) Error() string { return string(e) }
func (e existsError) Unwrap() error { return os.ErrExist }

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./~-]+$`)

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
			words[i] = shellWord(word)
		}
	}
	name := *title
	if name == "" {
		name = id
	}
	*every = strings.TrimPrefix(strings.Join(strings.Fields(*every), " "), "every ")
	j := job{ID: id, Name: name, Run: strings.Join(words, " "), Every: *every, Cron: *cron, Notify: *notify != "", NotifyCondition: *notify, Enabled: boolPtr(false)}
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
	fmt.Fprintf(a.stdout, "%s %s\n", a.out.green("Created"), a.jobPath(id))
	if j.Every != "" || j.Cron != "" {
		fmt.Fprintln(a.stdout)
		if err := a.next(id, "", 3, time.Now()); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "\nNext: test it with %s, then turn on its schedule with %s.\n", a.out.bold("loop once "+id), a.out.bold("loop enable "+id))
	} else {
		fmt.Fprintf(a.stdout, "Next: run it with %s. To schedule it, add every: or cron: with %s.\n", a.out.bold("loop once "+id), a.out.bold("loop edit "+id))
	}
	return nil
}

// setEnabledYAML edits or appends the top-level enabled field while preserving
// the rest of the job file, including comments.
func setEnabledYAML(body []byte, enabled bool) ([]byte, error) {
	lines := strings.Split(string(body), "\n")
	value := "enabled: false"
	if enabled {
		value = "enabled: true"
	}
	found := false
	for i, line := range lines {
		if strings.HasPrefix(line, "enabled:") {
			lines[i] = value
			found = true
			break
		}
	}
	if !found {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = append(lines[:len(lines)-1], value, "")
		} else {
			lines = append(lines, value)
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}

// updateJobEnabled writes the declarative enabled field into the job file,
// preserving the rest of the file, and mirrors it into the state file for older
// tools and locks.
func (a application) updateJobEnabled(target string, enabled bool) error {
	j, err := loadJob(a.root, target)
	if err != nil {
		return err
	}
	lock, err := a.catalogLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	rel := filepath.Join("loops", j.source)
	f, err := os.OpenInRoot(a.root, rel)
	if err != nil {
		return err
	}
	body, readErr := io.ReadAll(f)
	f.Close()
	if readErr != nil {
		return readErr
	}
	updated, err := setEnabledYAML(body, enabled)
	if err != nil {
		return err
	}
	var check job
	if err := decodeYAML(bytes.NewReader(updated), filepath.Join(a.root, rel), &check); err != nil {
		return err
	}
	if err := check.validateFields(); err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(a.root, rel), func(w io.Writer) error { _, err := w.Write(updated); return err }); err != nil {
		return err
	}
	return a.files.setEnabled(j.ID, enabled)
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
			return existsError(fmt.Sprintf("a job with ID %s already exists in %s; pick another ID or edit it with loop edit %s", j.ID, entry.name, j.ID))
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
			return existsError(fmt.Sprintf("a job with ID %s already exists; pick another ID or edit it with loop edit %s", j.ID, j.ID))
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
		if _, err := exec.LookPath("nano"); err == nil {
			editor = "nano"
		}
		fmt.Fprintf(a.stderr, "Opening %s in %s. Set $EDITOR to use another editor.\n", j.source, editor)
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
		cmd := editorCommand(ctx, editor, temp.Name())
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
		if j.hasTrigger() {
			desc = s.describe(j)
		}
		t.row(t.paint(j.ID, a.out.bold), t.paint(desc, dash(a.out)), t.paint(strings.Join(strings.Fields(j.Description), " "), a.out.dim))
	}
	if !idsOnly {
		err = t.write(a.stdout)
	}
	return errors.Join(err, errors.Join(issues...))
}

// listJobsJSON writes every job file as a JSON array, including files that
// fail to load, so scripts and agents see the same catalog as loop ls.
func (a application) listJobsJSON() error {
	entries, err := a.catalog()
	if err != nil {
		return err
	}
	type listed struct {
		ID          string `json:"id,omitempty"`
		Name        string `json:"name,omitempty"`
		Schedule    string `json:"schedule,omitempty"`
		Description string `json:"description,omitempty"`
		Enabled     bool   `json:"enabled"`
		File        string `json:"file"`
		Error       string `json:"error,omitempty"`
	}
	out := make([]listed, 0, len(entries))
	for _, entry := range entries {
		item := listed{File: filepath.Join(a.root, "loops", entry.name)}
		if entry.err != nil {
			item.Error = entry.err.Error()
			out = append(out, item)
			continue
		}
		j := entry.job
		item.ID, item.Name, item.Description = j.ID, j.Name, strings.Join(strings.Fields(j.Description), " ")
		if s, err := j.timing(a.settings.zone, true); err != nil {
			item.Error = err.Error()
		} else {
			item.Schedule = s.describe(j)
		}
		if item.Enabled, err = a.jobEnabled(j); err != nil {
			item.Error = err.Error()
		}
		out = append(out, item)
	}
	encoder := json.NewEncoder(a.stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(out)
}
