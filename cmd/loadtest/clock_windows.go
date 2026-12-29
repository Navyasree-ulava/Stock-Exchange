package main

import (
	"syscall"
	"time"
	"unsafe"
)

// The normal clock on Windows moves in steps of about half a millisecond,
// which is far longer than one match takes. This one is precise.
var (
	kernel    = syscall.NewLazyDLL("kernel32.dll")
	counter   = kernel.NewProc("QueryPerformanceCounter")
	frequency = func() int64 {
		var f int64
		kernel.NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&f)))
		return f
	}()
)

type ticks int64

func precise() ticks {
	var t int64
	counter.Call(uintptr(unsafe.Pointer(&t)))
	return ticks(t)
}

func (t ticks) since() time.Duration {
	return time.Duration(float64(precise()-t) / float64(frequency) * 1e9)
}
