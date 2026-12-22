package instancelock

import (
	stdlog "log"
	"runtime/debug"
)

// recoverGo — goroutine madhla panic poorna process kill karu naye (random restart tala).
// Vapar: go func() { defer recoverGo(); ... }()
func recoverGo() {
	if r := recover(); r != nil {
		stdlog.Printf("[PANIC-RECOVERED] goroutine panic: %v\n%s", r, debug.Stack())
	}
}
