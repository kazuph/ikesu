package plugin

import (
	"strings"
	"testing"
)

// Regression for the unbounded action output: a hook that writes far more
// than the cap must keep only the first actionOutputLimit bytes per stream
// and say that the rest was dropped.
func TestActionOutputIsCappedPerStream(t *testing.T) {
	t.Parallel()
	// 4 MiB per stream, well above the 64 KiB cap.
	e, p := actionEngine(t, minimal+`[[actions]]
id="flood"
title="Flood"
command=["/bin/sh","-c","head -c 4194304 /dev/zero | tr '\\000' a; head -c 4194304 /dev/zero | tr '\\000' b >&2"]
`)
	if _, _, err := e.Invoke(p.ID, "flood", Context{}); err != nil {
		t.Fatal(err)
	}
	e.Wait()
	logs, err := e.Store.Logs(p.ID, nil)
	if err != nil || len(logs) != 1 || logs[0].Status != "succeeded" || logs[0].Stdout == nil || logs[0].Stderr == nil {
		t.Fatalf("logs=%+v err=%v", logs, err)
	}
	for name, got := range map[string]string{"a": *logs[0].Stdout, "b": *logs[0].Stderr} {
		if len(got) > actionOutputLimit+256 {
			t.Fatalf("%s stream kept %d bytes, cap is %d", name, len(got), actionOutputLimit)
		}
		if !strings.HasPrefix(got, strings.Repeat(name, actionOutputLimit)) {
			t.Fatalf("%s stream does not start with the first %d bytes", name, actionOutputLimit)
		}
		if !strings.Contains(got, "output truncated") {
			t.Fatalf("%s stream does not mark truncation: %q", name, got[actionOutputLimit:])
		}
	}
}

func TestCappedOutputKeepsSmallOutputAndRuneBoundary(t *testing.T) {
	t.Parallel()
	var small cappedOutput
	small.Write([]byte("hello"))
	if got := small.String(); got != "hello" {
		t.Fatalf("small output changed: %q", got)
	}
	var big cappedOutput
	// A 3-byte rune straddles the cap: it must be dropped whole.
	big.Write([]byte(strings.Repeat("x", actionOutputLimit-1) + "あ" + "tail"))
	got := big.String()
	if !strings.HasPrefix(got, strings.Repeat("x", actionOutputLimit-1)+"\n[ikesu: output truncated") {
		t.Fatalf("truncated output = %q", got[actionOutputLimit-8:])
	}
}
