package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestGuardSandboxUsage(t *testing.T) {
	t.Parallel()
	for _, a := range [][]string{
		{},
		{"--"},
		{"--write"},
		{"--port", "x", "--", "true"},
		{"--port", "0", "--", "true"},
		{"--bogus", "--", "true"},
		{"--write", "/nonexistent-ikesu-sandbox", "--", "true"},
	} {
		var out, errs bytes.Buffer
		if code := Run(append([]string{"guard", "sandbox"}, a...), Options{Stdout: &out, Stderr: &errs}); code == 0 || errs.Len() == 0 {
			t.Errorf("%q: code=%d err=%q", a, code, errs.String())
		}
	}
	var out bytes.Buffer
	if code := Run([]string{"guard", "sandbox", "--help"}, Options{Stdout: &out, Stderr: &out}); code != 0 || !strings.Contains(out.String(), "--write") {
		t.Errorf("guard sandbox --help: %d %s", code, out.String())
	}
	out.Reset()
	Run([]string{"guard", "--help"}, Options{Stdout: &out, Stderr: &out})
	if !strings.Contains(out.String(), "guard sandbox") {
		t.Errorf("help lacks guard sandbox: %s", out.String())
	}
}
