//go:build race

package runtime

// raceEnabled reports a -race build, whose instrumentation makes code several
// times slower; wall-clock limits in tests scale by raceSlowdown.
const raceEnabled = true

const raceSlowdown = 5
