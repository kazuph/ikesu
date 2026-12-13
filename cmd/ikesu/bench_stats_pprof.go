//go:build pprof

package main

import (
	"encoding/json"
	paneruntime "github.com/kazuph/ikesu/internal/runtime"
	"math"
	"os"
	"path/filepath"
	"runtime/metrics"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Opt-in measurement only: ordinary binaries contain no sampler. Reading
// runtime/metrics avoids forcing a GC or the stop-the-world ReadMemStats call.
func init() {
	path := os.Getenv("IKESU_BENCH_STATS")
	if path == "" {
		return
	}
	path = strings.ReplaceAll(path, "{pid}", strconv.Itoa(os.Getpid()))
	path = strings.ReplaceAll(path, "{binary}", filepath.Base(os.Args[0]))
	file, err := os.Create(path)
	if err != nil {
		// PANIC: 計測ログを作れなければ、測定値なしで計測を続けず停止する。
		panic(err)
	}
	go func() {
		defer file.Close()
		encoder := json.NewEncoder(file)
		names := []string{"/gc/heap/allocs:bytes", "/gc/heap/frees:bytes", "/gc/heap/live:bytes", "/gc/heap/goal:bytes", "/memory/classes/heap/objects:bytes", "/memory/classes/heap/free:bytes", "/memory/classes/heap/unused:bytes", "/memory/classes/heap/released:bytes", "/memory/classes/total:bytes", "/gc/pauses:seconds", "/gc/cycles/total:gc-cycles", "/gc/scan/heap:bytes", "/cpu/classes/gc/total:cpu-seconds"}
		samples := make([]metrics.Sample, len(names))
		for i, name := range names {
			samples[i].Name = name
		}
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for range tick.C {
			metrics.Read(samples)
			var ts unix.Timespec
			if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
				return
			}
			record := map[string]any{"clock_ns": ts.Nano(), "pid": os.Getpid(), "panes": paneruntime.BenchPaneStats()}
			for _, sample := range samples {
				switch sample.Value.Kind() {
				case metrics.KindUint64:
					record[sample.Name] = sample.Value.Uint64()
				case metrics.KindFloat64:
					record[sample.Name] = sample.Value.Float64()
				case metrics.KindFloat64Histogram:
					histogram := sample.Value.Float64Histogram()
					// Infinite boundary values cannot be JSON numbers. Preserve them as
					// strings; finite bucket boundaries keep their original precision.
					bounds := make([]any, len(histogram.Buckets))
					for i, v := range histogram.Buckets {
						if math.IsInf(v, -1) {
							bounds[i] = "-Inf"
						} else if math.IsInf(v, 1) {
							bounds[i] = "+Inf"
						} else {
							bounds[i] = v
						}
					}
					record[sample.Name] = map[string]any{"buckets": bounds, "counts": histogram.Counts}
				}
			}
			if err := encoder.Encode(record); err != nil {
				return
			}
		}
	}()
}
