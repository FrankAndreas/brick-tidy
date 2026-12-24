// Package memtrim gives memory back after an upload. Decoded phone photos leave Go's heap larger than the process needs,
// and glibc (OpenCV's allocations) keeps what was freed; neither returns it by itself on a small machine, so a second
// after the last upload both are told to.
package memtrim

/*
#include <malloc.h>
*/
import "C"

import (
	"runtime/debug"
	"sync"
	"time"
)

// Delay is how long after the last Soon the memory is given back (the response is out by then).
const Delay = time.Second

var (
	mu    sync.Mutex
	timer *time.Timer
)

// Soon asks for the memory to be given back after Delay; a call before then moves it back, so a stream of uploads is
// trimmed once, after the last.
func Soon() {
	mu.Lock()
	defer mu.Unlock()
	if timer == nil {
		timer = time.AfterFunc(Delay, Now)
		return
	}
	timer.Reset(Delay)
}

// Now collects the garbage, returns Go's free pages to the system, and has glibc return its free memory.
func Now() {
	debug.FreeOSMemory()
	C.malloc_trim(0)
}
