package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Keys typed while the server is replaced twice in a row reach the program in
// the pane, each once and in order, whether the client already knew of the
// replacement or not.
func TestLiveHandoffKeepsKeysTypedMeanwhile(t *testing.T) {
	if runIsolatedParallel(t) {
		return
	}
	typeThroughHandoffs(t, binPath, binPath)
}

// The next version also restarts the client, which hands its keys over.
func TestUpgradeKeepsKeysTypedMeanwhile(t *testing.T) {
	if runIsolatedParallel(t) {
		return
	}
	current := strings.TrimPrefix(strings.TrimSpace(upgradeCommand(t, nil, binPath, "--version")), "ikesu ")
	typeThroughHandoffs(t, buildUpgradeFixture(t, "cmd/ikesu/main.go",
		fmt.Sprintf("const version = %q", current), fmt.Sprintf("const version = %q", current+"1")))
}

// It takes about seven seconds: the typing goes on for a second after two real
// handoffs, or after a build of the next version, a handoff and a client restart.
// typeThroughHandoffs takes about seven seconds: the typing goes on for a second
// after two real handoffs, or after a build of the next version, a handoff and a
// client restart.
func typeThroughHandoffs(t *testing.T, servers ...string) {
	t.Helper()
	s := startEnv(t, nil)
	s.waitFor("shell", 5*time.Second, func(text string) bool { return strings.Contains(text, "❯") })
	typed := filepath.Join(t.TempDir(), "typed")
	s.send("stty raw -echo; cat > '" + typed + "'\r")
	waitForSpaceGrantState(t, "the program in the pane", func() bool { _, err := os.Stat(typed); return err == nil })

	done := make(chan string, 1)
	go func() {
		for _, server := range servers {
			if out, err := s.cli("server", "live-handoff", "--import-exe", server); err != nil {
				done <- fmt.Sprintf("%v %s", err, out)
				return
			}
		}
		done <- ""
	}()
	var want strings.Builder
	after := -1
	for n := 0; after != 0; n++ {
		key := fmt.Sprintf("%05d,", n)
		want.WriteString(key)
		s.send(key)
		select {
		case failure := <-done:
			if failure != "" {
				t.Fatalf("handoff: %s", failure)
			}
			after = 300 // keep typing past the moment the client learns of it
		default:
			if after > 0 {
				after--
			}
		}
		s.pump(time.Now().Add(3 * time.Millisecond))
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := os.ReadFile(typed)
		if err == nil && string(got) == want.String() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s", typingDifference(want.String(), string(got)))
		}
		s.pump(time.Now().Add(20 * time.Millisecond))
	}
}

// typingDifference names the keys that are missing, repeated or out of order.
func typingDifference(want, got string) string {
	seen := map[string]int{}
	order, last := 0, ""
	for _, key := range strings.Split(strings.TrimSuffix(got, ","), ",") {
		seen[key]++
		if key < last {
			order++
		}
		last = key
	}
	var missing, repeated []string
	all := strings.Split(strings.TrimSuffix(want, ","), ",")
	for _, key := range all {
		switch {
		case seen[key] == 0:
			missing = append(missing, key)
		case seen[key] > 1:
			repeated = append(repeated, key)
		}
	}
	return fmt.Sprintf("typed %d keys: missing %d %v, repeated %d %v, out of order %d", len(all), len(missing), missing, len(repeated), repeated, order)
}
