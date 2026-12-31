package loop

import (
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// System cron runs these folders through run-parts, always as root.
var periodDirs = map[string]string{
	"cron.hourly": "hourly", "cron.daily": "daily", "cron.weekly": "weekly", "cron.monthly": "monthly",
}

var anacronPeriods = map[string]string{
	"@daily": "daily", "@weekly": "weekly", "@monthly": "monthly", "@yearly": "365 days", "@annually": "365 days",
}

// cronSkip says why cron and run-parts never run a file with this name.
func cronSkip(name string) string {
	switch {
	case strings.HasPrefix(name, ".") || strings.HasPrefix(name, "#"):
		return "hidden file, cron skips it"
	case strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".swp") || strings.HasSuffix(name, ".bak"):
		return "editor backup, cron skips it"
	case strings.Contains(name, ".dpkg-") || strings.Contains(name, ".rpmsave") ||
		strings.Contains(name, ".rpmnew") || strings.Contains(name, ".rpmorig") || strings.Contains(name, ".ucf-"):
		return "package manager leftover, cron skips it"
	}
	return ""
}

// dottedNote flags names Debian's cron and run-parts ignore but cronie runs.
func dottedNote(name string) string {
	if strings.Contains(name, ".") {
		return "Debian's cron skips file names with a dot; check that this one ran before you move it"
	}
	return ""
}

func addNote(item *importedJob, note string) {
	if note == "" {
		return
	}
	if item.note != "" {
		item.note += "; "
	}
	item.note += note
}

// systemCrontab reports whether path is /etc/crontab or a file in /etc/cron.d,
// where every line names the user it runs as.
func (a application) systemCrontab(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	dir, etc := filepath.Dir(abs), a.etcDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	if real, err := filepath.EvalSymlinks(etc); err == nil {
		etc = real
	}
	return dir == filepath.Join(etc, "cron.d") || dir == etc && filepath.Base(abs) == "crontab"
}

func (a application) systemCronPaths() []string {
	var paths []string
	for _, name := range []string{"crontab", "cron.d", "cron.hourly", "cron.daily", "cron.weekly", "cron.monthly", "anacrontab"} {
		path := filepath.Join(a.etcDir(), name)
		if _, err := os.Stat(path); err == nil {
			paths = append(paths, path)
		}
	}
	return paths
}

func fileOwner(info fs.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	uid := strconv.FormatUint(uint64(st.Uid), 10)
	if u, err := user.LookupId(uid); err == nil {
		return u.Username
	}
	return uid
}

// readCronPath reads a system crontab, a cron.d folder, a run-parts folder
// or an anacrontab. It returns the jobs and the files it skipped.
func (a application) readCronPath(path string, opt cronParse) ([]importedJob, []string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return a.readCronFile(path, info, opt)
	}
	if every, ok := periodDirs[filepath.Base(path)]; ok {
		return a.periodicJobs(path, every, opt)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, nil, err
	}
	var items []importedJob
	var skipped []string
	for _, entry := range entries {
		full := filepath.Join(path, entry.Name())
		if reason := cronSkip(entry.Name()); reason != "" {
			skipped = append(skipped, full+": "+reason)
			continue
		}
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			continue
		}
		found, more, err := a.readCronFile(full, info, opt)
		if errors.Is(err, fs.ErrPermission) {
			skipped = append(skipped, full+": permission denied")
			continue
		} else if err != nil {
			return nil, nil, err
		}
		items, skipped = append(items, found...), append(skipped, more...)
	}
	return items, skipped, nil
}

func (a application) readCronFile(path string, info fs.FileInfo, opt cronParse) ([]importedJob, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	lines := strings.Split(string(data), "\n")
	name := filepath.Base(path)
	if strings.Contains(name, "anacrontab") {
		// anacron runs as whoever owns the table: root for /etc/anacrontab,
		// you for a personal one started with anacron -t.
		return a.anacronJobs(lines, path, fileOwner(info), opt), nil, nil
	}
	opt.file, opt.prefix = path, idStem(opt.prefix, slug(name))
	items := importJobs(lines, opt, a.settings)
	for i := range items {
		items[i].undo = fmt.Sprintf("comment out line %d of %s", items[i].line+1, path)
		if filepath.Base(filepath.Dir(path)) == "cron.d" {
			addNote(&items[i], dottedNote(name))
		}
	}
	return items, nil, nil
}

func (a application) periodicJobs(dir, every string, opt cronParse) ([]importedJob, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var items []importedJob
	var skipped []string
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(dir, name)
		if reason := cronSkip(name); reason != "" {
			skipped = append(skipped, full+": "+reason)
			continue
		}
		info, err := os.Stat(full)
		if err != nil {
			skipped = append(skipped, full+": "+err.Error())
			continue
		}
		if !info.Mode().IsRegular() {
			skipped = append(skipped, full+": not a regular file")
			continue
		}
		if info.Mode()&0o111 == 0 {
			skipped = append(skipped, full+": not executable, so cron does not run it")
			continue
		}
		j := job{
			ID:          idStem(opt.prefix, every, slug(name)),
			Name:        name,
			Description: "Imported from " + full,
			Run:         shellQuote(full),
			Every:       every,
			CatchUp:     every != "hourly",
		}
		var notes []string
		if j.CatchUp {
			notes = append(notes, "catch-up on, as anacron runs it after the machine was off")
		}
		if note := dottedNote(name); note != "" {
			notes = append(notes, note)
		}
		hash := fnv.New32a()
		fmt.Fprint(hash, full)
		item := importedJob{line: -1, text: full, file: dir, job: j,
			source: fmt.Sprintf("%s:%08x", j.ID, hash.Sum32()),
			undo:   fmt.Sprintf("remove %s or chmod -x it", full)}
		opt.finish(&item, "root", notes, a.settings)
		items = append(items, item)
	}
	return items, skipped, nil
}

// anacronPeriod turns an anacron period (days, or @monthly and friends) into
// an every: value.
func anacronPeriod(period string) (string, bool) {
	if every, ok := anacronPeriods[period]; ok {
		return every, true
	}
	days, err := strconv.Atoi(period)
	switch {
	case err != nil || days <= 0:
		return "", false
	case days == 1:
		return "daily", true
	case days == 7:
		return "weekly", true
	}
	return fmt.Sprintf("%d days", days), true
}

func (a application) anacronJobs(lines []string, path, runsAs string, opt cronParse) []importedJob {
	env := map[string]string{}
	shell, mail := "/bin/sh", ""
	var dropped []string
	var items []importedJob
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := assignment.FindStringSubmatch(line); m != nil {
			switch m[1] {
			case "SHELL":
				shell = m[2]
			case "MAILTO":
				mail = m[2]
			case "START_HOURS_RANGE", "RANDOM_DELAY":
				dropped = append(dropped, m[1])
			default:
				env[m[1]] = m[2]
			}
			continue
		}
		period, rest := splitWord(line)
		delay, rest := splitWord(rest)
		name, command := splitWord(rest)
		item := importedJob{line: i, text: line, file: path, undo: fmt.Sprintf("comment out line %d of %s", i+1, path)}
		if command == "" {
			item.blocked, item.note = true, "expected a period, a delay, a job name and a command"
			items = append(items, item)
			continue
		}
		every, ok := anacronPeriod(period)
		if !ok {
			item.blocked, item.note = true, fmt.Sprintf("unknown anacron period %q", period)
			items = append(items, item)
			continue
		}
		item.job = job{
			ID:          idStem(opt.prefix, slug(name)),
			Name:        name,
			Description: fmt.Sprintf("Imported from %s line %d", path, i+1),
			Run:         command,
			Every:       every,
			CatchUp:     true,
			Shell:       shell,
			Env:         maps.Clone(env),
		}
		var notes []string
		if delay != "0" {
			notes = append(notes, fmt.Sprintf("the %s-minute start delay is dropped", delay))
		}
		if len(dropped) > 0 {
			notes = append(notes, strings.Join(dropped, " and ")+" not supported, dropped")
		}
		if mail != "" {
			item.job.Notify, item.job.NotifyCondition = true, "failure"
			notes = append(notes, mailNotification())
		}
		hash := fnv.New32a()
		fmt.Fprint(hash, line)
		item.source = fmt.Sprintf("%s:%08x", item.job.ID, hash.Sum32())
		opt.finish(&item, runsAs, notes, a.settings)
		items = append(items, item)
	}
	return items
}

func (a application) importCronD(args []string) error {
	flags := commandFlags("import cron.d")
	write := flags.Bool("write", false, "stage disabled jobs")
	prefix := flags.String("prefix", "", "prefix job IDs")
	selected := flags.String("job", "", "limit to a single generated job ID")
	asMe := flags.Bool("run-as-me", false, "import jobs cron runs as another user")
	paths, err := options(flags, args[1:])
	if err != nil {
		return err
	}
	if *prefix != "" && !jobID.MatchString(*prefix) {
		return fmt.Errorf("%w: invalid prefix", errUsage)
	}
	if len(paths) == 0 {
		if paths = a.systemCronPaths(); len(paths) == 0 {
			fmt.Fprintf(a.stdout, "No system cron files in %s.\n", a.etcDir())
			return nil
		}
	}
	opt := cronParse{prefix: *prefix, system: true, account: a.account(), asMe: *asMe}
	var imports []importedJob
	eligible := 0
	for _, path := range paths {
		items, skipped, err := a.readCronPath(path, opt)
		if errors.Is(err, fs.ErrPermission) {
			fmt.Fprintf(a.stdout, "skip %s: permission denied\n", path)
			continue
		} else if err != nil {
			return err
		}
		for _, reason := range skipped {
			fmt.Fprintf(a.stdout, "skip %s\n", reason)
		}
		file := ""
		var group []importedJob
		for _, item := range items {
			if *selected != "" && item.job.ID != *selected {
				continue
			}
			if item.file != file {
				a.showImports(group)
				group = nil
				file = item.file
				fmt.Fprintf(a.stdout, "\n%s\n", a.out.bold(file))
			}
			group = append(group, item)
			if !item.blocked {
				eligible++
			}
		}
		a.showImports(group)
		imports = append(imports, items...)
	}
	if !*write {
		if eligible > 0 {
			fmt.Fprintf(a.stdout, "\nPreview only. Stage %d disabled jobs with loop import cron.d --write.\n", eligible)
		}
		return nil
	}
	lock, err := a.catalogLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	staged := 0
	for _, item := range imports {
		if item.blocked || *selected != "" && item.job.ID != *selected {
			continue
		}
		if _, err := a.stageImport(item, true); err != nil {
			return err
		}
		staged++
		fmt.Fprintf(a.stdout, "Staged %s. Test it with loop once %s, then %s before loop schedule enable %s.\n", item.job.ID, item.job.ID, item.undo, item.job.ID)
	}
	if staged == 0 {
		return errors.New("no eligible imports matched")
	}
	return nil
}
