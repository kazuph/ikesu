// Package guarded serializes access to a value through callbacks.
package guarded

import "sync"

// Guarded holds a value behind a mutex. Its zero value holds the zero value of T.
// A Guarded must not be copied after first use.
//
// Go cannot prevent callbacks from retaining *T or aliases into the value
// after the lock is released. Unlike a Rust borrow, this lifetime is a caller
// obligation. Callbacks must also avoid re-entering the same Guarded.
type Guarded[T any] struct {
	mu    sync.Mutex
	value T
}

// New returns a Guarded initialized with v.
func New[T any](v T) *Guarded[T] { return &Guarded[T]{value: v} }

// Do calls f with the value under the lock.
func (g *Guarded[T]) Do(f func(*T)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(&g.value)
}

// Get calls f with the value under the lock and returns the result of f.
func Get[T, R any](g *Guarded[T], f func(*T) R) R {
	g.mu.Lock()
	defer g.mu.Unlock()
	return f(&g.value)
}
