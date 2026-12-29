//go:build !windows

package main

import "time"

type ticks time.Time

func precise() ticks { return ticks(time.Now()) }

func (t ticks) since() time.Duration { return time.Since(time.Time(t)) }
