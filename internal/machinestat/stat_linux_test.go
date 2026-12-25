//go:build linux

package machinestat

import "testing"

func TestParseProcStat(t *testing.T) {
	c, ok := parseProcStat("cpu  10 20 30 400 50 6 7 8 9 9\ncpu0 1 1 1 1\n")
	if !ok || c.busy != 81 || c.total != 531 {
		t.Fatalf("counters = %+v, %v", c, ok)
	}
	if _, ok := parseProcStat("intr 1 2 3 4 5\n"); ok {
		t.Fatal("a line of another kind was read")
	}
}

func TestParseMeminfo(t *testing.T) {
	if got := value(parseMeminfo("MemTotal: 1000 kB\nMemFree: 100 kB\nMemAvailable: 630 kB\n")); got != 37 {
		t.Fatalf("memory = %d%%, want 37%%", got)
	}
	if got := parseMeminfo("MemTotal: 1000 kB\n"); got != nil {
		t.Fatalf("memory without MemAvailable = %d%%", *got)
	}
}
