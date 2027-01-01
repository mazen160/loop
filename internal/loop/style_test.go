//go:build !windows

package loop

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite golden files in testdata")

func TestHelpGolden(t *testing.T) {
	var out bytes.Buffer
	writeHelp(&out, "")
	golden := filepath.Join("testdata", "help.golden")
	if *update {
		if err := os.WriteFile(golden, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Errorf("help output changed; run go test ./internal/loop -run TestHelpGolden -update\n%s", out.String())
	}
	if bytes.Contains(out.Bytes(), []byte("\x1b[")) {
		t.Error("help written to a buffer contains escape codes")
	}
}

func TestTableAlignsPaintedCells(t *testing.T) {
	for _, on := range []bool{false, true} {
		st := style{on: on}
		tb := table{style: st}
		tb.header("JOB", "RESULT", "NEXT")
		tb.row(tb.paint("backup", st.bold), tb.paint("ok", st.result), "-")
		tb.row("a-much-longer-id", tb.paint("failed 1", st.result), "soon")
		var out bytes.Buffer
		if err := tb.write(&out); err != nil {
			t.Fatal(err)
		}
		plain := stripEscapes(out.String())
		want := "JOB               RESULT    NEXT\n" +
			"backup            ok        -\n" +
			"a-much-longer-id  failed 1  soon\n"
		if plain != want {
			t.Errorf("color=%v: got\n%s\nwant\n%s", on, plain, want)
		}
		if !on && plain != out.String() {
			t.Error("plain table contains escape codes")
		}
	}
}

func TestHumanSpan(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		got, want string
	}{
		{ago(now.Add(-30*time.Second), now), "30s ago"},
		{ago(now.Add(-5*time.Minute), now), "5m ago"},
		{in(now.Add(3*time.Hour), now), "in 3h"},
		{in(now.Add(72*time.Hour), now), "in 3d"},
		{in(now.Add(-time.Hour), now), "in 0s"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func stripEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
