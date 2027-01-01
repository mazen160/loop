//go:build !windows

package loop

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestCommandHelpAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"banner", nil, 0, ".--->---.    .--->---."},
		{"home locations", []string{"--help"}, 0, "~/.loop/loops/"},
		{"run help", []string{"run", "-once", "--help"}, 0, "loop run [-once]"},
		{"schedule help", []string{"help", "schedule"}, 0, "loop schedule list"},
		{"once help", []string{"once", "--help"}, 0, "loop once <target>"},
		{"missing target", []string{"run"}, 2, "Try 'loop run --help'."},
		{"list with target", []string{"schedule", "list", "example"}, 2, "list takes no arguments"},
		{"unknown command", []string{"invalid"}, 2, "unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(context.Background(), tc.args, &stdout, &stderr); code != tc.code {
				t.Fatalf("exit status %d, want %d", code, tc.code)
			}
			output, unused := stdout.String(), stderr.String()
			if tc.code != 0 {
				output, unused = unused, output
			}
			if !strings.Contains(output, tc.want) || strings.Contains(output, "\x1b[") || unused != "" {
				t.Fatalf("stdout=%q stderr=%q, want %q", stdout.String(), stderr.String(), tc.want)
			}
		})
	}
}

func TestParseRunOnceAndSchedule(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want command
	}{
		{[]string{"run", "example"}, command{action: "run", target: "example"}},
		{[]string{"run", "-once", "example"}, command{action: "once", target: "example"}},
		{[]string{"once", "sample.yaml"}, command{action: "once", target: "sample.yaml"}},
		{[]string{"schedule", "list"}, command{action: "list"}},
		{[]string{"schedule", "disable", "example"}, command{action: "disable", target: "example"}},
	} {
		if got, err := parseCommand(tc.args); err != nil || got != tc.want {
			t.Errorf("parseCommand(%v) = %+v, %v, want %+v", tc.args, got, err, tc.want)
		}
	}
}
