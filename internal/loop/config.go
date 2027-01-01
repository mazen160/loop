package loop

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"
	"go.yaml.in/yaml/v3"
)

type job struct {
	source              string
	ID                  string            `yaml:"id"`
	Name                string            `yaml:"name"`
	Description         string            `yaml:"description,omitempty"`
	Run                 string            `yaml:"run"`
	Notify              bool              `yaml:"notify,omitempty"`
	NotifyCondition     string            `yaml:"notify-condition,omitempty"`
	Every               string            `yaml:"every,omitempty"`
	Cron                string            `yaml:"cron,omitempty"`
	Timezone            string            `yaml:"timezone,omitempty"`
	Workdir             string            `yaml:"workdir,omitempty"`
	Shell               string            `yaml:"shell,omitempty"`
	LoginShell          bool              `yaml:"login-shell,omitempty"`
	Env                 map[string]string `yaml:"env,omitempty"`
	Timeout             string            `yaml:"timeout,omitempty"`
	Retries             int               `yaml:"retries,omitempty"`
	RetryDelay          string            `yaml:"retry-delay,omitempty"`
	CatchUp             bool              `yaml:"catch-up,omitempty"`
	On                  []string          `yaml:"on,omitempty"`
	NotifyCommand       string            `yaml:"notify-command,omitempty"`
	NotifyWebhook       string            `yaml:"notify-webhook,omitempty"`
	NotifyIncludeOutput bool              `yaml:"notify-include-output,omitempty"`
	Enabled             *bool             `yaml:"enabled,omitempty"`
	Needs               []string          `yaml:"needs,omitempty"`
	RunAs               string            `yaml:"run-as,omitempty"`
}

type config struct {
	Retention        string            `yaml:"logs-retention"`
	OutputRetention  string            `yaml:"output-retention"`
	HistoryRetention string            `yaml:"history-retention"`
	Timezone         string            `yaml:"timezone"`
	Env              map[string]string `yaml:"env"`
}

type runtimeConfig struct {
	outputRetention, historyRetention time.Duration
	zone                              *time.Location
	env                               map[string]string
}

var (
	jobID       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	humanPeriod = regexp.MustCompile(`^([0-9]+)\s*([a-z]+)$`)
	cronParser  = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	runAsName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)
)

func readYAML(root, name string, dst any) error {
	path := filepath.Join(root, name)
	f, err := os.OpenInRoot(root, name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file", path)
	}
	if !ownerWritable(info) {
		return fmt.Errorf("%s must be writable only by its owner; run chmod go-w %s", path, path)
	}
	return decodeYAML(f, path, dst)
}

// ownerWritable reports whether only the current user can modify the file.
// Group write is allowed for a user private group: a group named after the
// user and set as their primary group, which systems with umask 002 create.
func ownerWritable(info fs.FileInfo) bool {
	perm := info.Mode().Perm()
	if perm&0o002 != 0 {
		return false
	}
	if perm&0o020 == 0 {
		return true
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return false
	}
	account, err := user.Current()
	gid := strconv.FormatUint(uint64(stat.Gid), 10)
	if err != nil || account.Gid != gid {
		return false
	}
	group, err := user.LookupGroupId(gid)
	return err == nil && group.Name == account.Username
}

func decodeYAML(r io.Reader, path string, dst any) error {
	decoder := yaml.NewDecoder(r)
	decoder.KnownFields(true)
	if err := decoder.Decode(dst); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%s: %w", path, readableYAMLError(err))
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return fmt.Errorf("%s: expected a single YAML document", path)
	}
	return nil
}

var unknownField = regexp.MustCompile(`field (\S+) not found in type \S+`)

// readableYAMLError rewrites decoder errors that name Go types, such as
// "line 3: field evry not found in type loop.job", as `line 3: unknown key "evry"`.
func readableYAMLError(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return err
	}
	lines := make([]string, len(typeErr.Errors))
	for i, line := range typeErr.Errors {
		lines[i] = unknownField.ReplaceAllString(line, `unknown key "$1"`)
	}
	return errors.New(strings.Join(lines, "; "))
}

func isYAMLFile(name string) bool {
	ext := filepath.Ext(name)
	return ext == ".yaml" || ext == ".yml"
}

// missingJob reads as a plain sentence but still matches os.ErrNotExist.
type missingJob string

func (e missingJob) Error() string        { return string(e) }
func (e missingJob) Is(target error) bool { return target == os.ErrNotExist }

func loadJob(root, target string) (job, error) {
	saved := jobID.MatchString(target)
	name := target
	if saved {
		name += ".yaml"
	} else {
		if !isYAMLFile(target) {
			return job{}, fmt.Errorf("invalid job ID or YAML template %q", target)
		}
		name = filepath.Base(target)
		if strings.HasPrefix(name, ".") {
			return job{}, fmt.Errorf("template %q must not be a hidden file", target)
		}
		if target != name && filepath.Dir(filepath.Clean(target)) != filepath.Join(root, "loops") {
			return job{}, fmt.Errorf("template %q must be in ~/.loop/loops", target)
		}
	}

	rel := filepath.Join("loops", name)
	path := filepath.Join(root, rel)
	var j job
	if err := readYAML(root, rel, &j); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return job{}, missingJob(fmt.Sprintf("no job %s: %s does not exist. Run loop ls to see your jobs, or loop add to create one.", target, path))
		}
		return job{}, err
	}
	if err := j.validate(path); err != nil {
		return job{}, err
	}
	if saved && j.ID != target {
		return job{}, fmt.Errorf("%s: id %q must match the filename", path, j.ID)
	}
	j.source = name
	return j, nil
}

func (j *job) validate(path string) error {
	if err := j.validateFields(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func (j *job) validateFields() error {
	if !jobID.MatchString(j.ID) {
		return errors.New("id must be 1–64 letters, digits, hyphens, or underscores and start with a letter or digit")
	}
	if strings.TrimSpace(j.Name) == "" || strings.TrimSpace(j.Run) == "" {
		return errors.New("name and run are required")
	}
	switch j.NotifyCondition {
	case "":
		j.NotifyCondition = "failure"
	case "always", "success", "failure", "change":
	default:
		return errors.New("notify-condition must be always, success, failure, or change")
	}
	for key, value := range map[string]string{"timeout": j.Timeout, "retry-delay": j.RetryDelay} {
		if value != "" {
			if _, err := parseDuration(value); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	if j.Retries < 0 {
		return errors.New("retries must be non-negative")
	}
	for _, event := range j.On {
		if event != "login" && event != "wake" {
			return fmt.Errorf("unknown event %q (use login or wake)", event)
		}
	}
	seenNeeds := map[string]bool{}
	for _, need := range j.Needs {
		if !jobID.MatchString(need) {
			return fmt.Errorf("needs: %q is not a valid job ID", need)
		}
		if need == j.ID {
			return errors.New("needs cannot include the job itself")
		}
		if seenNeeds[need] {
			return fmt.Errorf("needs lists %q twice", need)
		}
		seenNeeds[need] = true
	}
	if j.RunAs != "" && !runAsName.MatchString(j.RunAs) {
		return fmt.Errorf("run-as %q is not a valid account name", j.RunAs)
	}
	if j.NotifyWebhook != "" {
		u, err := url.Parse(j.NotifyWebhook)
		if err != nil || u == nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("notify-webhook requires an HTTP or HTTPS URL")
		}
	}
	return validateEnv(j.Env)
}

func loadSettings(root string) (runtimeConfig, error) {
	path := filepath.Join(root, "config.yaml")
	cfg := config{HistoryRetention: "90 days"}
	if err := readYAML(root, "config.yaml", &cfg); err != nil && !errors.Is(err, os.ErrNotExist) {
		return runtimeConfig{}, err
	}
	if cfg.OutputRetention == "" {
		cfg.OutputRetention = cfg.Retention
	}
	if cfg.OutputRetention == "" {
		cfg.OutputRetention = "1 day"
	}
	output, err := parseDuration(cfg.OutputRetention)
	if err != nil {
		return runtimeConfig{}, fmt.Errorf("%s: output-retention: %w", path, err)
	}
	history, err := parseDuration(cfg.HistoryRetention)
	if err != nil {
		return runtimeConfig{}, fmt.Errorf("%s: history-retention: %w", path, err)
	}
	zone, err := loadTimezone(cfg.Timezone, time.Local)
	if err != nil {
		return runtimeConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := validateEnv(cfg.Env); err != nil {
		return runtimeConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	return runtimeConfig{output, history, zone, cfg.Env}, nil
}

func loadConfig(root string) (time.Duration, *time.Location, error) {
	settings, err := loadSettings(root)
	return settings.outputRetention, settings.zone, err
}

const (
	day   = 24 * time.Hour
	week  = 7 * day
	month = 30 * day // elapsed time; use cron for calendar months
)

// durationUnits maps every accepted unit spelling to its length.
var durationUnits = map[string]time.Duration{
	"s": time.Second, "sec": time.Second, "secs": time.Second, "second": time.Second, "seconds": time.Second,
	"m": time.Minute, "min": time.Minute, "mins": time.Minute, "minute": time.Minute, "minutes": time.Minute,
	"h": time.Hour, "hr": time.Hour, "hrs": time.Hour, "hour": time.Hour, "hours": time.Hour,
	"d": day, "day": day, "days": day,
	"w": week, "wk": week, "wks": week, "week": week, "weeks": week,
	"mo": month, "month": month, "months": month,
}

// periodWords are single words for one unit, such as every: hourly.
var periodWords = map[string]time.Duration{
	"secondly": time.Second, "minutely": time.Minute, "hourly": time.Hour,
	"daily": day, "weekly": week, "monthly": month,
}

// parseDuration accepts Go durations (90s, 1h30m), an amount and a unit
// (30 mins, 2 hours, 1 week), a bare unit (minute, hour), or a period word
// (hourly, daily, weekly, monthly). A month is 30 days.
func parseDuration(value string) (time.Duration, error) {
	value = strings.ToLower(strings.Join(strings.Fields(value), " "))
	value = strings.TrimPrefix(value, "every ") // every: "every 5 mins" reads naturally too
	if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
		return duration, nil
	}
	if unit, ok := periodWords[value]; ok {
		return unit, nil
	}
	if unit, ok := durationUnits[value]; ok && len(value) > 2 {
		return unit, nil
	}
	if parts := humanPeriod.FindStringSubmatch(value); parts != nil {
		unit, ok := durationUnits[parts[2]]
		amount, err := strconv.ParseInt(parts[1], 10, 64)
		if ok && err == nil && amount > 0 && amount <= math.MaxInt64/int64(unit) {
			return time.Duration(amount) * unit, nil
		}
	}
	return 0, fmt.Errorf("expected a positive duration such as 30 mins, 2 hours, hourly, or daily, got %q", value)
}

func loadTimezone(name string, fallback *time.Location) (*time.Location, error) {
	if name == "" {
		if fallback == nil {
			fallback = time.Local
		}
		return fallback, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("timezone %q: %w", name, err)
	}
	return loc, nil
}

type timing struct {
	interval time.Duration
	cron     cron.Schedule
	timezone *time.Location
}

// hasTrigger reports whether the job runs on a schedule, event, or dependency.
func (j job) hasTrigger() bool {
	return j.Every != "" || j.Cron != "" || len(j.On) > 0 || len(j.Needs) > 0
}

func (j job) timing(fallback *time.Location, once bool) (timing, error) {
	loc, err := loadTimezone(j.Timezone, fallback)
	if err != nil {
		return timing{}, err
	}
	switch {
	case j.Every != "" && j.Cron != "":
		return timing{}, errors.New("specify only one of every or cron")
	case j.Every != "":
		interval, err := parseDuration(j.Every)
		if err != nil {
			return timing{}, fmt.Errorf("every: %w", err)
		}
		return timing{interval: interval, timezone: loc}, nil
	case j.Cron != "":
		if len(strings.Fields(j.Cron)) != 5 || strings.Contains(j.Cron, "=") {
			return timing{}, errors.New("cron requires five fields, with the timezone set separately")
		}
		spec, err := cronParser.Parse(j.Cron)
		if err != nil {
			return timing{}, fmt.Errorf("cron: %w", err)
		}
		return timing{cron: spec, timezone: loc}, nil
	case once || len(j.On) != 0 || len(j.Needs) != 0:
		return timing{timezone: loc}, nil
	default:
		return timing{}, errors.New("a scheduled run requires either every or cron")
	}
}

func (s timing) describe(j job) string {
	if s.cron != nil {
		return fmt.Sprintf("Cron %s (%s)", strings.Join(strings.Fields(j.Cron), " "), s.timezone)
	}
	if s.interval == 0 {
		var parts []string
		if len(j.On) != 0 {
			parts = append(parts, "on "+strings.Join(j.On, ", "))
		}
		if len(j.Needs) != 0 {
			parts = append(parts, "after "+strings.Join(j.Needs, ", "))
		}
		if len(parts) == 0 {
			return "On demand"
		}
		desc := strings.Join(parts, ", ")
		return strings.ToUpper(desc[:1]) + desc[1:]
	}
	every := strings.TrimPrefix(strings.ToLower(strings.Join(strings.Fields(j.Every), " ")), "every ")
	if _, ok := periodWords[every]; ok {
		return strings.ToUpper(every[:1]) + every[1:] // Hourly, Daily
	}
	return "Every " + every
}

func (s timing) first(now time.Time) time.Time {
	if s.cron != nil {
		return s.cron.Next(now.In(s.timezone))
	}
	return now
}

func (s timing) next(previous, now time.Time) time.Time {
	if s.cron != nil {
		return s.cron.Next(now.In(s.timezone))
	}
	elapsed := max(0, now.Sub(previous))
	return previous.Add(elapsed - elapsed%s.interval).Add(s.interval)
}
