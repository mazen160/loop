package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var assignment = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)
var slugParts = regexp.MustCompile(`[^a-z0-9]+`)

type importedJob struct {
	line    int    // index into the source file; -1 when the source is a script
	text    string // the source line, or the script path
	file    string // the source file, for system imports
	job     job
	source  string
	note    string
	blocked bool
	keep    bool // runs as another user, so it stays in cron
	undo    string
}

// mailNotification says what happens to a MAILTO line: a macOS desktop
// notification, which other platforms ignore.
func mailNotification() string {
	if runtime.GOOS == "darwin" {
		return "MAILTO mapped to a desktop failure notification"
	}
	return "MAILTO dropped: desktop notifications are macOS only; add notify-command"
}

func (item importedJob) result() string {
	switch {
	case item.keep:
		return "keep in cron"
	case item.blocked:
		return "manual review"
	}
	return item.job.ID
}

func (item importedJob) timing() string {
	switch {
	case item.job.Cron != "":
		return item.job.Cron
	case item.job.Every != "":
		return "every " + item.job.Every
	case len(item.job.On) > 0:
		return "on " + strings.Join(item.job.On, ", ")
	}
	return "manual"
}

// showImports prints a preview table: the source line, the job ID Loop would
// create (or why it would not), its schedule, and the original command, with
// any note under its row.
func (a application) showImports(items []importedJob) {
	if len(items) == 0 {
		return
	}
	t := table{style: a.out}
	t.header("LINE", "JOB", "SCHEDULE", "SOURCE")
	for _, item := range items {
		where := "-"
		if item.line >= 0 {
			where = fmt.Sprint(item.line + 1)
		}
		result := t.paint(item.result(), a.out.bold)
		if item.blocked || item.keep {
			result = t.paint(item.result(), a.out.yellow)
		}
		t.row(where, result, item.timing(), t.paint(item.text, a.out.dim))
		if item.note != "" {
			t.row("", "", "", t.paint("↳ "+item.note, a.out.yellow))
		}
	}
	t.write(a.stdout)
}

// account is the user Loop runs jobs as.
func (a application) account() string {
	if a.user != "" {
		return a.user
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

func (a application) etcDir() string {
	if a.etc != "" {
		return a.etc
	}
	return "/etc"
}

// knownUser reports whether a word at the start of a crontab command is more
// likely a user name than a program.
func knownUser(account string) func(string) bool {
	return func(name string) bool {
		if name == account || name == "root" {
			return true
		}
		if _, err := exec.LookPath(name); err == nil {
			return false
		}
		_, err := user.Lookup(name)
		return err == nil
	}
}

var cronAliases = map[string]string{
	"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
	"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
}

func splitCron(line string, count int) (string, string) {
	remaining := strings.TrimSpace(line)
	fields := make([]string, 0, count)
	for range count {
		end := strings.IndexAny(remaining, " \t")
		if end < 0 {
			return "", ""
		}
		fields = append(fields, remaining[:end])
		remaining = strings.TrimLeft(remaining[end:], " \t")
	}
	return strings.Join(fields, " "), remaining
}

func cronCommand(command string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(command); i++ {
		if command[i] == '\\' && i+1 < len(command) {
			if command[i+1] == '%' {
				out.WriteByte('%')
			} else {
				out.WriteString(command[i : i+2])
			}
			i++
		} else if command[i] == '%' {
			return command, false
		} else {
			out.WriteByte(command[i])
		}
	}
	return out.String(), true
}

// cronParse says how to read one crontab file.
type cronParse struct {
	prefix  string
	system  bool   // /etc/crontab and cron.d: a user field comes before the command
	account string // the user Loop runs jobs as
	asMe    bool   // import lines that cron runs as another user anyway
	isUser  func(string) bool
	file    string
}

// splitWord cuts the first blank-separated word off s.
func splitWord(s string) (string, string) {
	s = strings.TrimSpace(s)
	end := strings.IndexAny(s, " \t")
	if end < 0 {
		return s, ""
	}
	return s[:end], strings.TrimLeft(s[end:], " \t")
}

func slug(s string) string {
	return strings.Trim(slugParts.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func idStem(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	stem := strings.Trim(strings.Join(kept, "-"), "-")
	if len(stem) > 55 {
		stem = strings.TrimRight(stem[:55], "-")
	}
	if stem == "" {
		stem = "job"
	}
	return stem
}

// finish applies the checks every import shares: who the job runs as, field
// validation and the schedule.
func (opt cronParse) finish(item *importedJob, runsAs string, notes []string, zone runtimeConfig) {
	if runsAs != "" && runsAs != opt.account {
		if opt.asMe {
			notes = append(notes, fmt.Sprintf("cron ran it as %s; Loop will run it as %s", runsAs, opt.account))
		} else {
			notes = append(notes, fmt.Sprintf("runs as %s; Loop runs jobs as %s. Keep it in cron, or pass --run-as-me if it does not need %s", runsAs, opt.account, runsAs))
			item.blocked, item.keep = true, true
		}
	}
	if err := item.job.validateFields(); err != nil {
		notes = append(notes, err.Error())
		item.blocked = true
	}
	if _, err := item.job.timing(zone.zone, false); err != nil {
		notes = append(notes, err.Error())
		item.blocked = true
	}
	item.note = strings.Join(notes, "; ")
}

func importJobs(lines []string, opt cronParse, zone runtimeConfig) []importedJob {
	env := map[string]string{}
	shell, timezone, mail := "/bin/sh", "", ""
	var out []importedJob
	duplicate := map[string]int{}
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := assignment.FindStringSubmatch(line); m != nil {
			value := m[2]
			if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
				value = value[1 : len(value)-1]
			}
			switch m[1] {
			case "SHELL":
				shell = value
			case "MAILTO":
				mail = value
			case "CRON_TZ":
				timezone = value
			case "TZ":
				timezone = value
				env[m[1]] = value
			default:
				env[m[1]] = value
			}
			continue
		}
		fields := 5
		if strings.HasPrefix(line, "@") {
			fields = 1
		}
		spec, command := splitCron(line, fields)
		runsAs := ""
		if opt.system && command != "" {
			runsAs, command = splitWord(command)
		}
		if spec == "" || command == "" {
			note := "expected a schedule and shell command"
			if opt.system {
				note = "expected a schedule, a user and a shell command"
			}
			out = append(out, importedJob{line: i, text: line, file: opt.file, blocked: true, note: note})
			continue
		}
		job := job{Run: command, Cron: spec, Shell: shell, Timezone: timezone, Env: maps.Clone(env)}
		if opt.file != "" {
			job.Description = fmt.Sprintf("Imported from %s line %d", opt.file, i+1)
		}
		var notes []string
		blocked := false
		if spec == "@reboot" {
			// There is no boot trigger yet, and login is not equivalent. Keep
			// @reboot out of automatic imports rather than changing its meaning.
			job.Cron, job.On = "", nil
			blocked = true
			notes = append(notes, "@reboot needs manual review: Loop has no boot trigger yet (login is not the same as boot)")
		} else if alias, ok := cronAliases[spec]; ok {
			job.Cron = alias
		}
		if mail != "" {
			job.Notify, job.NotifyCondition = true, "failure"
			notes = append(notes, mailNotification())
		}
		decoded, valid := cronCommand(command)
		if !valid {
			notes = append(notes, "unescaped % needs manual review for cron stdin")
			blocked = true
		} else {
			job.Run = decoded
		}
		if strings.Contains(command, ">/dev/null") {
			notes = append(notes, "output redirection retained")
		}
		first := strings.Fields(command)[0]
		if !opt.system && opt.isUser != nil && !strings.Contains(first, "/") && opt.isUser(first) {
			notes = append(notes, fmt.Sprintf("%q looks like the user field of a system crontab; use loop import cron.d", first))
			blocked = true
		}

		duplicate[line]++
		name := slug(filepath.Base(first))
		hash := fnv.New32a()
		fmt.Fprintf(hash, "%s\n%d", line, duplicate[line])
		job.ID = fmt.Sprintf("%s-%08x", idStem(opt.prefix, name), hash.Sum32())
		job.Name = name
		if job.Name == "" {
			job.Name = "job"
		}
		item := importedJob{line: i, text: line, file: opt.file, job: job, source: fmt.Sprintf("%s:%08x", job.ID, hash.Sum32()), blocked: blocked}
		opt.finish(&item, runsAs, notes, zone)
		out = append(out, item)
	}
	return out
}

func (a application) cronTool(ctx context.Context, input []byte) ([]byte, error) {
	if a.crontab != nil {
		return a.crontab(ctx, input)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	args := []string{"-l"}
	if input != nil {
		args = []string{"-"}
	}
	cmd := exec.CommandContext(ctx, "crontab", args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		if input == nil && strings.Contains(stderr.String(), "no crontab for") {
			return []byte{}, nil
		}
		return nil, fmt.Errorf("crontab %s: %w (%s)", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}

func (a application) importCrontab(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "crontab" {
		return fmt.Errorf("%w: use loop import crontab or loop import cron.d", errUsage)
	}
	flags := commandFlags("import crontab")
	write := flags.Bool("write", false, "stage disabled jobs")
	path := flags.String("file", "", "read exported user crontab")
	prefix := flags.String("prefix", "", "prefix job IDs")
	disable := flags.Bool("disable-source", false, "comment out selected source entries")
	restore := flags.Bool("restore", false, "restore the most recent cutover backup")
	selected := flags.String("job", "", "limit to a single generated job ID")
	rest, err := options(flags, args[1:])
	if err != nil {
		return err
	}
	if len(rest) != 0 || *disable && *path != "" || *restore && (*disable || *path != "" || *write || *selected != "") {
		return fmt.Errorf("%w: restore is standalone, and disabling source requires the current crontab", errUsage)
	}
	if *prefix != "" && !jobID.MatchString(*prefix) {
		return fmt.Errorf("%w: invalid prefix", errUsage)
	}
	if *restore {
		lock, err := a.catalogLock()
		if err != nil {
			return err
		}
		defer lock.Close()
		return a.restoreCrontab(ctx)
	}
	var source []byte
	if *path != "" {
		if a.systemCrontab(*path) {
			return fmt.Errorf("%s is a system crontab, where each line names the user it runs as; use loop import cron.d %s", *path, *path)
		}
		source, err = os.ReadFile(*path)
	} else {
		source, err = a.cronTool(ctx, nil)
	}
	if err != nil {
		return err
	}
	lines := strings.Split(string(source), "\n")
	account := a.account()
	imports := importJobs(lines, cronParse{prefix: *prefix, account: account, isUser: knownUser(account)}, a.settings)
	var shown []importedJob
	eligible := 0
	for _, item := range imports {
		if *selected != "" && item.job.ID != *selected {
			continue
		}
		shown = append(shown, item)
		if !item.blocked && !item.keep {
			eligible++
		}
	}
	if len(shown) == 0 {
		switch {
		case *selected != "":
			return fmt.Errorf("no crontab entry imports as %s; run loop import crontab to see the IDs", *selected)
		case *path != "":
			fmt.Fprintf(a.stdout, "No cron entries found in %s.\n", *path)
		default:
			fmt.Fprintf(a.stdout, "No crontab entries found for %s. Nothing to import.\n", account)
		}
		return nil
	}
	a.showImports(shown)
	if !*write && !*disable {
		if eligible > 0 {
			fmt.Fprintf(a.stdout, "\nPreview only; nothing was changed. Stage one job, disabled, with %s.\n", a.out.bold("loop import crontab --write --job <id>"))
		}
		return nil
	}
	lock, err := a.catalogLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	var selectedJobs []importedJob
	for _, item := range imports {
		if item.blocked || *selected != "" && item.job.ID != *selected {
			continue
		}
		ok, err := a.stageImport(item, *write)
		if err != nil {
			return err
		}
		if !ok {
			if *disable {
				return fmt.Errorf("stage %s with --write before disabling its source", item.job.ID)
			}
			continue
		}
		selectedJobs = append(selectedJobs, item)
	}
	if len(selectedJobs) == 0 {
		return errors.New("no eligible imports matched")
	}
	if *disable {
		return a.disableCrontab(ctx, source, lines, selectedJobs)
	}
	for _, item := range selectedJobs {
		fmt.Fprintf(a.stdout, "Test %s with loop once %s. Disable its original cron entry before enabling the Loop schedule.\n", item.job.ID, item.job.ID)
	}
	return nil
}

func (a application) stageImport(item importedJob, write bool) (bool, error) {
	id := item.job.ID
	state, err := a.files.state(id)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(a.jobPath(id)); err == nil {
		if state.Source != item.source {
			return false, fmt.Errorf("import ID %s collides with an existing job; use --prefix", id)
		}
		if _, err := loadJob(a.root, id); err != nil {
			return false, err
		}
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if !write {
		return false, nil
	}
	if state.Source != "" && state.Source != item.source {
		return false, fmt.Errorf("state for %s belongs to a different import", id)
	}
	if err := a.files.updateState(id, func(s *jobState) error {
		disabled := false
		s.Enabled, s.Source = &disabled, item.source
		return nil
	}); err != nil {
		return false, err
	}
	return true, a.createJob(item.job)
}

type cronBackup struct {
	After string   `json:"after"`
	Jobs  []string `json:"jobs"`
}

func (a application) disableCrontab(ctx context.Context, source []byte, lines []string, items []importedJob) error {
	var backup cronBackup
	for _, item := range items {
		enabled, err := a.files.enabled(item.job.ID)
		if err != nil {
			return err
		}
		if enabled {
			return fmt.Errorf("pause %s in Loop before disabling its source", item.job.ID)
		}
		line := lines[item.line]
		ending := ""
		if strings.HasSuffix(line, "\r") {
			line, ending = strings.TrimSuffix(line, "\r"), "\r"
		}
		updated := "# moved to loop: " + item.job.ID + " " + line
		fmt.Fprintf(a.stderr, "-%s\n+%s\n", line, updated)
		lines[item.line] = updated + ending
		backup.Jobs = append(backup.Jobs, item.job.ID)
	}
	if err := a.confirm("Apply these changes to the current user's crontab?"); err != nil {
		return err
	}
	var stateLocks []*os.File
	defer func() {
		for _, lock := range stateLocks {
			lock.Close()
		}
	}()
	for _, id := range backup.Jobs {
		lock, err := a.files.stateLock(id, "state", true)
		if err != nil {
			return err
		}
		stateLocks = append(stateLocks, lock)
		enabled, err := a.files.enabled(id)
		if err != nil {
			return err
		}
		if enabled {
			return fmt.Errorf("%s was enabled while confirming cutover; pause it before retrying", id)
		}
	}
	current, err := a.cronTool(ctx, nil)
	if err != nil {
		return err
	}
	if !bytes.Equal(source, current) {
		return errors.New("crontab changed since preview; run import again")
	}
	backup.After = strings.Join(lines, "\n")
	if backup.After != "" && !strings.HasSuffix(backup.After, "\n") {
		backup.After += "\n"
	}
	path := filepath.Join(a.files.stateDir, "crontab.backup."+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := replaceFile(path, func(w io.Writer) error { _, err := w.Write(source); return err }); err != nil {
		return err
	}
	if err := writeJSON(path+".json", backup); err != nil {
		return err
	}
	if _, err := a.cronTool(ctx, []byte(backup.After)); err != nil {
		return err
	}
	for _, id := range backup.Jobs {
		fmt.Fprintf(a.stdout, "Enable %s with loop schedule enable %s\n", id, id)
	}
	fmt.Fprintf(a.stdout, "Backup %s\n", path)
	return nil
}

func (a application) restoreCrontab(ctx context.Context) error {
	files, err := filepath.Glob(filepath.Join(a.files.stateDir, "crontab.backup.*.json"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("no crontab backup found")
	}
	manifest := files[len(files)-1]
	var backup cronBackup
	if err := readJSON(manifest, &backup); err != nil {
		return err
	}
	original, err := os.ReadFile(strings.TrimSuffix(manifest, ".json"))
	if err != nil {
		return err
	}
	current, err := a.cronTool(ctx, nil)
	if err != nil {
		return err
	}
	if string(current) != backup.After {
		return errors.New("crontab differs from the recorded cutover; review the backup and merge intervening changes manually")
	}
	fmt.Fprintf(a.stderr, "Restore crontab from %s and pause Loop jobs %s.\n", strings.TrimSuffix(manifest, ".json"), strings.Join(backup.Jobs, ", "))
	if err := a.confirm("Restore the previous crontab?"); err != nil {
		return err
	}
	var locks []*os.File
	defer func() {
		for _, lock := range locks {
			lock.Close()
		}
	}()
	for _, id := range backup.Jobs {
		if !jobID.MatchString(id) {
			return fmt.Errorf("invalid backed-up job ID %q", id)
		}
		lock, err := a.files.stateLock(id, "run", false)
		if err != nil {
			return fmt.Errorf("wait for %s to finish: %w", id, err)
		}
		locks = append(locks, lock)
	}
	current, err = a.cronTool(ctx, nil)
	if err != nil {
		return err
	}
	if string(current) != backup.After {
		return errors.New("crontab changed while waiting for confirmation")
	}
	prior := make(map[string]jobState, len(backup.Jobs))
	priorYAML := make(map[string][]byte, len(backup.Jobs))
	yamlPath := make(map[string]string, len(backup.Jobs))
	for _, id := range backup.Jobs {
		lock, err := a.files.stateLock(id, "state", true)
		if err != nil {
			return err
		}
		locks = append(locks, lock)
		state, err := a.files.state(id)
		if err != nil {
			return err
		}
		prior[id] = state
		path := a.jobPath(id)
		body, err := os.ReadFile(path)
		if err == nil {
			priorYAML[id], yamlPath[id] = body, path
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	paused := make([]string, 0, len(backup.Jobs))
	pausedYAML := make([]string, 0, len(backup.Jobs))
	restoreStates := func(err error) error {
		for _, id := range pausedYAML {
			err = errors.Join(err, replaceFile(yamlPath[id], func(w io.Writer) error {
				_, writeErr := w.Write(priorYAML[id])
				return writeErr
			}))
		}
		for _, id := range paused {
			err = errors.Join(err, writeJSON(a.files.statePath(id), prior[id]))
		}
		return err
	}
	for _, id := range backup.Jobs {
		state := prior[id]
		enabled := false
		state.Enabled = &enabled
		if err := writeJSON(a.files.statePath(id), state); err != nil {
			return restoreStates(err)
		}
		paused = append(paused, id)
		priorBody, ok := priorYAML[id]
		if !ok {
			continue
		}
		updated, err := setEnabledYAML(priorBody, false)
		if err != nil {
			return restoreStates(err)
		}
		var check job
		if err := decodeYAML(bytes.NewReader(updated), yamlPath[id], &check); err != nil {
			return restoreStates(err)
		}
		if err := check.validateFields(); err != nil {
			return restoreStates(err)
		}
		if err := replaceFile(yamlPath[id], func(w io.Writer) error {
			_, writeErr := w.Write(updated)
			return writeErr
		}); err != nil {
			return restoreStates(err)
		}
		pausedYAML = append(pausedYAML, id)
	}
	_, err = a.cronTool(ctx, append([]byte{}, original...))
	if err != nil {
		actual, checkErr := a.cronTool(context.WithoutCancel(ctx), nil)
		if checkErr == nil && string(actual) == backup.After {
			return restoreStates(err)
		}
		return fmt.Errorf("restore could not be verified; Loop jobs are paused: %w", err)
	}
	fmt.Fprintf(a.stdout, "Restored %s\n", strings.TrimSuffix(manifest, ".json"))
	return nil
}
