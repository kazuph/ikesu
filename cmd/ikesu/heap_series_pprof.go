//go:build pprof

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"
)

// Explicitly scheduled, post-GC heap snapshots are opt-in diagnostics only.
// Ordinary builds contain neither the sampler nor its goroutine.
func init() {
	prefix := os.Getenv("IKESU_HEAP_SERIES")
	if prefix == "" {
		return
	}
	prefix = strings.ReplaceAll(prefix, "{pid}", strconv.Itoa(os.Getpid()))
	var targets []time.Duration
	for _, value := range strings.Split(os.Getenv("IKESU_HEAP_SERIES_AT"), ",") {
		at, err := time.ParseDuration(value)
		if err != nil || at <= 0 || len(targets) > 0 && at <= targets[len(targets)-1] {
			// PANIC: 計測時刻が正の昇順でなければ、指定した順序のスナップショットを保証できない。
			panic("IKESU_HEAP_SERIES_AT must contain increasing positive durations")
		}
		targets = append(targets, at)
	}
	start := time.Now()
	go func() {
		for _, at := range targets {
			timer := time.NewTimer(max(0, time.Until(start.Add(at))))
			<-timer.C
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			profile := fmt.Sprintf("%s-%s.heap", prefix, at)
			file, err := os.Create(profile)
			if err != nil {
				// PANIC: スナップショットの出力先を作れなければ、計測を停止する。
				panic(err)
			}
			if err = pprof.WriteHeapProfile(file); err != nil {
				file.Close()
				// PANIC: ヒーププロファイルの書き込みに失敗したら、不完全な成果物のまま計測を続けない。
				panic(err)
			}
			if err = file.Close(); err != nil {
				// PANIC: プロファイルを閉じる際の失敗も、この測定の出力失敗として扱う。
				panic(err)
			}
			record := struct {
				At                                           string
				PID                                          int
				ElapsedSeconds                               float64
				HeapAlloc, HeapInuse, HeapIdle, HeapReleased uint64
				NumGC                                        uint32
				Goroutines                                   int
				Profile                                      string
			}{at.String(), os.Getpid(), time.Since(start).Seconds(), stats.HeapAlloc, stats.HeapInuse, stats.HeapIdle, stats.HeapReleased, stats.NumGC, runtime.NumGoroutine(), profile}
			data, err := json.Marshal(record)
			if err != nil {
				// PANIC: 計測メタデータを符号化できなければ、検証できるスナップショットの組を残せない。
				panic(err)
			}
			if err = os.WriteFile(fmt.Sprintf("%s-%s.json", prefix, at), append(data, '\n'), 0600); err != nil {
				// PANIC: 計測メタデータを保存できなければ、不完全な測定結果を受け入れず停止する。
				panic(err)
			}
		}
	}()
}
