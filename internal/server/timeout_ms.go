package server

import (
	"math"
	"time"
)

// maxTimeoutMS is the largest timeout_ms that converts to a time.Duration
// without overflowing (about 292 years).
const maxTimeoutMS = uint64(math.MaxInt64 / int64(time.Millisecond))

// timeoutMSTooLarge is the message every API returns for a timeout_ms above
// maxTimeoutMS.
const timeoutMSTooLarge = "timeout_ms is too large"

// timeoutMS converts an optional timeout_ms, using fallback when it is
// absent. ok is false when the value would overflow time.Duration; callers
// reject the request with timeoutMSTooLarge instead of waiting for a
// negative (already expired) duration.
func timeoutMS(ms *uint64, fallback time.Duration) (d time.Duration, ok bool) {
	if ms == nil {
		return fallback, true
	}
	if *ms > maxTimeoutMS {
		return 0, false
	}
	return time.Duration(*ms) * time.Millisecond, true
}
