package cli

import (
	"bufio"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// docs/formal/live-handoff: the CLI's live-handoff request is bounded. A
// server that never answers makes the request fail instead of hanging.
func TestLiveHandoffRequestIsBounded(t *testing.T) {
	original := liveHandoffTimeout
	liveHandoffTimeout = 200 * time.Millisecond
	defer func() { liveHandoffTimeout = original }()
	dir, err := os.MkdirTemp("/tmp", "ikesu-handoff-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	release := make(chan struct{})
	defer close(release)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = api.ReadRequest(bufio.NewReader(conn))
		<-release
	}()
	r := &runner{o: Options{Getenv: sockEnv(sock)}}
	result := make(chan error, 1)
	go func() {
		_, err := r.request("cli:server:live-handoff", api.MethodServerLiveHandoff, api.ServerLiveHandoffParams{})
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("live-handoff request error = %v, want a deadline", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("live-handoff request did not end at its deadline")
	}
}
