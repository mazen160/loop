package loop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type catalogEntry struct {
	name string
	job  job
	err  error
}

func (a application) catalog() ([]catalogEntry, error) { return a.scanCatalog(nil) }

type cachedDefinition struct {
	info  fs.FileInfo
	entry catalogEntry
}

func (a application) scanCatalog(cache map[string]cachedDefinition) ([]catalogEntry, error) {
	root, err := os.OpenRoot(a.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), "loops")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var jobs []catalogEntry
	found := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		// Dotfiles are in-progress copies from loop edit and loop add.
		if !isYAMLFile(name) || strings.HasPrefix(name, ".") {
			continue
		}
		info, err := root.Stat(filepath.Join("loops", name))
		if err != nil {
			jobs = append(jobs, catalogEntry{name: name, err: err})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		found[name] = true
		if prior, ok := cache[name]; ok && os.SameFile(prior.info, info) &&
			info.Size() == prior.info.Size() && info.ModTime().Equal(prior.info.ModTime()) &&
			info.Mode() == prior.info.Mode() {
			jobs = append(jobs, prior.entry)
			continue
		}
		j, err := loadJob(a.root, name)
		definition := catalogEntry{name, j, err}
		if cache != nil {
			cache[name] = cachedDefinition{info, definition}
		}
		jobs = append(jobs, definition)
	}
	for name := range cache {
		if !found[name] {
			delete(cache, name)
		}
	}
	return jobs, nil
}

type daemonInfo struct {
	PID       int               `json:"pid,omitzero"`
	Version   string            `json:"version,omitzero"`
	Started   time.Time         `json:"started,omitzero"`
	Heartbeat time.Time         `json:"heartbeat,omitzero"`
	Jobs      map[string]string `json:"jobs,omitempty"`
	Problems  map[string]string `json:"problems,omitempty"`
}

type worker struct {
	job      job
	settings runtimeConfig
	stop     chan struct{}
	cancel   context.CancelFunc
	events   chan string
	done     chan struct{}
	stopping bool
}

func (w *worker) retire() {
	if !w.stopping {
		close(w.stop)
		if w.cancel != nil {
			w.cancel()
		}
		w.stopping = true
	}
}

func (w *worker) event(name string) {
	if !w.stopping {
		select {
		case w.events <- name:
		default:
		}
	}
}

type daemonLog struct {
	path string
	mu   sync.Mutex
}

func (d *daemonLog) print(message string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(d.path), 0o700); err != nil {
		return
	}
	if info, err := os.Stat(d.path); err == nil && info.Size() >= 1<<20 {
		if err := os.Rename(d.path, d.path+".1"); err != nil {
			return
		}
	}
	file, err := os.OpenFile(d.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%s %s\n", time.Now().Format(time.RFC3339), strings.ReplaceAll(message, "\n", " "))
}

func (a application) daemonPath() string {
	// A job may be named daemon, so the supervisor heartbeat has its own namespace.
	return filepath.Join(a.files.stateDir, "supervisor", "daemon.json")
}

func (a application) daemon(ctx context.Context, poll time.Duration) error {
	lock, err := acquire(filepath.Join(a.files.stateDir, "daemon.lock"), false)
	if errors.Is(err, errBusy) {
		var existing daemonInfo
		if readJSON(a.daemonPath(), &existing) == nil && existing.PID > 0 {
			return fmt.Errorf("the daemon is already running (PID %d)", existing.PID)
		}
		return errors.New("the daemon is already running")
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := loadSettings(a.root)
	if err != nil {
		return err
	}

	a.supervising = true
	a.daemonLog = &daemonLog{path: filepath.Join(a.files.logDir, "daemon.log")}
	a.daemonLog.print("started")
	info := daemonInfo{PID: os.Getpid(), Version: version, Started: time.Now().UTC()}
	workers := make(map[string]*worker)
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		for _, w := range workers {
			<-w.done
		}
		a.daemonLog.print("stopped")
		os.Remove(a.daemonPath())
	}()

	login := a.newLogin(ctx)
	cache := make(map[string]cachedDefinition)
	completed := make(chan string, 64)
	// Workers for a job held elsewhere retry on every scan. Log the hand-off
	// once, and again only after the daemon has owned the job in between.
	var busyMu sync.Mutex
	busyLogged := make(map[string]bool)
	scan := func(wake bool) error {
		problems := make(map[string]string)
		if settings, err := loadSettings(a.root); err == nil {
			current = settings
		} else {
			problems["config.yaml"] = err.Error()
		}
		entries, err := a.scanCatalog(cache)
		if err != nil {
			return err
		}
		deps := dependencyErrors(entries)
		seen, usedIDs := make(map[string]bool), make(map[string]string)
		for key, w := range workers {
			select {
			case <-w.done:
				delete(workers, key)
			default:
			}
		}
		for _, entry := range entries {
			name, j := entry.name, entry.job
			w := workers[name]
			if entry.err != nil {
				seen[name], problems[name] = true, entry.err.Error()
				a.keepPrevious(w, wake)
				continue
			}
			if depErr := deps[name]; depErr != "" {
				seen[name], problems[name] = true, depErr
				a.keepPrevious(w, wake)
				continue
			}
			if !j.hasTrigger() {
				continue
			}
			seen[name] = true
			if other, duplicate := usedIDs[j.ID]; duplicate {
				problems[name] = fmt.Sprintf("job ID %s is also defined in %s", j.ID, other)
				if w != nil {
					w.retire()
				}
				continue
			}
			usedIDs[j.ID] = name
			spec, err := j.timing(current.zone, false)
			if err != nil {
				problems[name] = err.Error()
				a.keepPrevious(w, wake)
				continue
			}
			enabled, err := a.jobEnabled(j)
			if err != nil {
				problems[name] = err.Error()
				if w != nil {
					w.retire()
				}
				continue
			}
			if !enabled {
				if w != nil {
					w.retire()
				}
				continue
			}
			if w != nil {
				if !reflect.DeepEqual(w.job, j) || !w.settings.sameSettings(current) {
					if !w.stopping {
						a.daemonLog.print("reloading " + name)
						w.retire()
					}
				} else if wake {
					w.event("wake")
				}
				continue
			}
			wctx, wcancel := context.WithCancel(ctx)
			w = &worker{job: j, settings: current, stop: make(chan struct{}), cancel: wcancel, events: make(chan string, 8), done: make(chan struct{})}
			workers[name] = w
			child := a
			child.settings, child.interactive = current, false
			child.onSuccess = func(id string) {
				select {
				case completed <- id:
				case <-ctx.Done():
				}
			}
			if login && slices.Contains(j.On, "login") {
				w.event("login")
			}
			if wake {
				w.event("wake")
			}
			if len(j.Needs) > 0 {
				w.event("needs")
			}
			go func() {
				defer close(w.done)
				err := child.scheduleJob(ctx, wctx, w.stop, w.events, j, spec)
				if errors.Is(err, errBusy) {
					busyMu.Lock()
					first := !busyLogged[j.ID]
					busyLogged[j.ID] = true
					busyMu.Unlock()
					if first {
						child.daemonLog.print(j.ID + " is held by another runner; the daemon takes over when it stops")
					}
				} else if err != nil {
					child.report(err)
				}
			}()
		}
		for name, w := range workers {
			if !seen[name] {
				w.retire()
			}
		}
		login = false
		for name, problem := range problems {
			if problem != info.Problems[name] {
				a.daemonLog.print(name + ": " + problem)
			}
		}
		info.Problems = problems
		info.Jobs = make(map[string]string)
		for name, w := range workers {
			runner, held, _ := a.files.runner(w.job.ID)
			if held && runner.Owner == "daemon" && runner.PID == os.Getpid() {
				info.Jobs[w.job.ID] = name
			}
		}
		busyMu.Lock()
		for id := range info.Jobs {
			delete(busyLogged, id)
		}
		busyMu.Unlock()
		info.Heartbeat = time.Now().UTC()
		return writeJSON(a.daemonPath(), info)
	}

	if err := scan(false); err != nil {
		return err
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	last := time.Now().Round(0)
	for {
		select {
		case <-ctx.Done():
			return nil
		case id := <-completed:
			for _, w := range workers {
				if slices.Contains(w.job.Needs, id) {
					w.event("needs")
				}
			}
		case <-tick.C:
			wall := time.Now().Round(0)
			wake := wall.Sub(last) > poll+30*time.Second
			last = wall
			if err := scan(wake); err != nil {
				a.report(err)
			}
		}
	}
}

func (a application) newLogin(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if runtime.GOOS == "darwin" {
		boot, _ = exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "kern.boottime").Output()
	}
	session := strings.TrimSpace(string(boot))
	if account, err := user.Current(); err == nil {
		if output, err := exec.CommandContext(ctx, "/usr/bin/who").Output(); err == nil {
			for line := range strings.Lines(string(output)) {
				parts := strings.Fields(line)
				if len(parts) > 2 && parts[0] == account.Username && (parts[1] == "console" || strings.HasPrefix(parts[1], "tty")) {
					session += "\n" + strings.TrimSpace(line)
					break
				}
			}
		}
	}
	if session == "" {
		session = "unknown session"
	}
	path := filepath.Join(filepath.Dir(a.daemonPath()), "login")
	body, _ := os.ReadFile(path)
	if string(body) == session {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		a.report(err)
		return false
	}
	if err := replaceFile(path, func(w io.Writer) error { _, err := io.WriteString(w, session); return err }); err != nil {
		a.report(err)
		return false
	}
	return true
}

func (a application) keepPrevious(w *worker, wake bool) {
	if w == nil {
		return
	}
	if enabled, err := a.jobEnabled(w.job); err != nil || !enabled {
		w.retire()
	} else if wake {
		w.event("wake")
	}
}

func (left runtimeConfig) sameSettings(right runtimeConfig) bool {
	return left.outputRetention == right.outputRetention && left.historyRetention == right.historyRetention &&
		left.zone.String() == right.zone.String() && maps.Equal(left.env, right.env)
}
