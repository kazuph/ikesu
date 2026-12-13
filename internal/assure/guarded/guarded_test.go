package guarded

import (
	"sync"
	"testing"
)

func TestConcurrentUpdates(t *testing.T) {
	g := New(2)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 100 {
				g.Do(func(value *int) { *value++ })
				Get(g, func(value *int) int { return *value })
			}
		})
	}
	workers.Wait()
	if got := Get(g, func(value *int) int { return *value }); got != 802 {
		t.Fatalf("counter = %d, want 802", got)
	}
}
