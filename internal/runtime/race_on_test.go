//go:build race

package runtime

// raceSlowdown scales wall-clock limits in tests: the -race instrumentation
// makes code several times slower.
const raceSlowdown = 5
