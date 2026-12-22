package main

import (
	"log"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// cgroupMemLimit — container cha memory limit (bytes). 0 = limit nahi / kalala nahi.
func cgroupMemLimit() int64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err == nil && v > 0 && v < 1<<50 {
			return v
		}
	}
	return 0
}

// setupMemory — Go GC la container limit mahit nasto => heap vadhat jato ani OOM-kill (random restart).
// Soft limit = ~65% (baki ffmpeg/streams sathi). GOMEMLIMIT env set asel tar toch vaparto.
func setupMemory() {
	if os.Getenv("GOMEMLIMIT") == "" {
		if lim := cgroupMemLimit(); lim > 0 {
			soft := lim * 65 / 100
			debug.SetMemoryLimit(soft)
			log.Printf("[MEM] container limit=%dMB -> Go soft limit=%dMB", lim>>20, soft>>20)
		}
	}
	// Fakt dhoka asel tevha log: heap limit chya 75% var kiva goroutines khup (leak signal).
	// Normal veli kahich print hot nahi; dhoka asla tari 30 min madhe ekdach.
	go func() {
		defer func() { _ = recover() }()
		t := time.NewTicker(2 * time.Minute)
		defer t.Stop()
		var m runtime.MemStats
		var last time.Time
		limit := cgroupMemLimit()
		for range t.C {
			runtime.ReadMemStats(&m)
			g := runtime.NumGoroutine()
			high := (limit > 0 && int64(m.HeapInuse) > limit*75/100) || (limit == 0 && m.HeapInuse > 400<<20) || g > 1500
			if high && time.Since(last) > 30*time.Minute {
				last = time.Now()
				log.Printf("[MEM-WARN] heap=%dMB sys=%dMB goroutines=%d", m.HeapInuse>>20, m.Sys>>20, g)
			}
		}
	}()
}
