package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 2026-12-24: 起動した直後に、保存の期限を過ぎた回答の整理が重なると、片付けが片付けを呼び続けた。
// 72分のあいだ CPU を約400% 使い、ほかのマシンへ毎秒何本も ssh をつないでいた。
func TestCleanupOfOldAnswersComesToAnEnd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "ikesu")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho x >> '"+calls+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := NewRichService("test", bin, filepath.Join(dir, "state"), func(string) {})
	t.Cleanup(r.Stop)
	// ほかのマシンの添付が1つあると、片付けのたびにそのマシンへつなぐ。
	if _, err := r.Store.directory("attachments", "m1", "dec-remote"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * RichRetentionDuration).UnixMilli()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			if err := r.Resolve(context.Background(), "local", fmt.Sprintf("dec-%d", i), "answered", old); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	count := func() int {
		raw, _ := os.ReadFile(calls)
		return strings.Count(string(raw), "x")
	}
	// 期限を過ぎた添付が全部消えるまで待ち、その後は片付けが動かないことを見る。
	local := filepath.Join(r.Store.Root, "attachments", "local")
	deadline := time.Now().Add(20 * time.Second)
	for {
		entries, _ := os.ReadDir(local)
		left, err := r.Store.PendingResolutions("")
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 && len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d attachments and %d records left", len(entries), len(left))
		}
		time.Sleep(20 * time.Millisecond)
	}
	last, same := -1, 0
	for same < 10 {
		if n := count(); n == last {
			same++
		} else {
			last, same = n, 0
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cleanup still runs after %d connections", last)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
