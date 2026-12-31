package loop

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// style paints terminal output. The zero value writes plain text, which is
// what pipes, files, NO_COLOR and TERM=dumb get.
type style struct{ on bool }

func styleFor(w io.Writer) style { return style{on: colorEnabled(w)} }

func (s style) paint(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s style) bold(t string) string   { return s.paint("1", t) }
func (s style) dim(t string) string    { return s.paint("2", t) }
func (s style) cyan(t string) string   { return s.paint("36", t) }
func (s style) green(t string) string  { return s.paint("32", t) }
func (s style) red(t string) string    { return s.paint("31", t) }
func (s style) yellow(t string) string { return s.paint("33", t) }

// result colors a run result or job state word by what it means.
func (s style) result(word string) string {
	head, _, _ := strings.Cut(word, " ")
	switch head {
	case "ok", "running", "enabled":
		return s.green(word)
	case "failed", "timeout", "interrupted", "unknown", "invalid", "stopped":
		return s.red(word)
	case "skipped", "missed", "starting", "disabled", "no":
		return s.yellow(word)
	case "-", "manual":
		return s.dim(word)
	}
	return word
}

// table aligns columns by their visible width, so painted cells line up.
// Its layout matches text/tabwriter with padding 2: every column but the
// last is padded to its widest cell plus two spaces.
type table struct {
	style style
	rows  [][]cell
}

type cell struct{ text, painted string }

func (t *table) header(cols ...string) {
	row := make([]cell, len(cols))
	for i, c := range cols {
		row[i] = cell{c, t.style.dim(c)}
	}
	t.rows = append(t.rows, row)
}

// row adds a line; each value is a plain string or a cell from paint.
func (t *table) row(values ...any) {
	row := make([]cell, len(values))
	for i, v := range values {
		switch v := v.(type) {
		case cell:
			row[i] = v
		default:
			text := fmt.Sprint(v)
			row[i] = cell{text, text}
		}
	}
	t.rows = append(t.rows, row)
}

func (t *table) paint(text string, painter func(string) string) cell {
	return cell{text, painter(text)}
}

func (t *table) write(w io.Writer) error {
	var widths []int
	for _, row := range t.rows {
		for i, c := range row {
			if i >= len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(c.text))
		}
	}
	var b strings.Builder
	for _, row := range t.rows {
		for i, c := range row {
			b.WriteString(c.painted)
			if i < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c.text)+2))
			}
		}
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// ago describes how long before now a time was, such as "5m ago".
func ago(t, now time.Time) string {
	return humanSpan(now.Sub(t)) + " ago"
}

// in describes how long after now a time is, such as "in 2h".
func in(t, now time.Time) string {
	return "in " + humanSpan(t.Sub(now))
}

func humanSpan(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// dash dims a cell that holds only "-", and leaves other text alone.
func dash(s style) func(string) string {
	return func(t string) string {
		if t == "-" {
			return s.dim(t)
		}
		return t
	}
}
