package teststate

import "testing"

// RequireType checks the concrete type of a test value before returning it.
func RequireType[T any](t testing.TB, value any) T {
	t.Helper()
	typed, ok := value.(T)
	if !ok {
		t.Fatalf("value %v has type %T, want %T", value, value, typed)
	}
	return typed
}
