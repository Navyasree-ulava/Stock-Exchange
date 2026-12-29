package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"stockexchange/internal/app"
	"stockexchange/internal/engine"
)

// soak lets the robots trade by themselves and keeps checking that every rule
// holds and that memory does not keep growing. The robots act six times
// faster than normal, so that anything that grows shows up sooner.
func soak(length time.Duration) {
	dir, err := os.MkdirTemp("", "exchange-soak-")
	check(err)
	defer os.RemoveAll(dir)
	cfg := app.Config{Dir: dir, Bots: true, BotPace: 100 * time.Millisecond, SnapshotEvery: 10_000}
	a, err := app.Start(cfg)
	check(err)

	fmt.Printf("\nRobots trading for %v, checking all rules every second\n%8s %10s %10s %12s %10s\n", length, "time", "commands", "accounts", "memory", "waiting")
	began := time.Now()
	report := max(length/20, time.Second)
	var memory []float64
	var hash string
	checks := 0
	for next := report; ; time.Sleep(time.Second) {
		var problem error
		var accounts, waiting int
		check(a.Engine.Read(context.Background(), func(s *engine.State) {
			problem = s.Check()
			accounts, waiting = s.Accounts(), len(s.Snapshot().Orders)
		}))
		check(problem)
		checks++
		passed := time.Since(began)
		if passed < next {
			continue
		}
		next += report
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		mb := float64(m.HeapAlloc) / (1 << 20)
		memory = append(memory, mb)
		fmt.Printf("%8s %10d %10d %10.1fMB %10d\n", passed.Round(time.Second), a.Engine.Seq(), accounts, mb, waiting)
		if passed >= length {
			break
		}
	}
	check(a.Close())

	// The state must also survive a restart unchanged.
	for i := range 2 {
		store, state, _, err := engine.OpenStore(engine.StoreOptions{Dir: dir})
		check(err)
		check(store.Close())
		if i == 1 && state.Hash() != hash {
			check(fmt.Errorf("two restarts gave different states"))
		}
		hash = state.Hash()
	}
	half, end := memory[len(memory)/2], memory[len(memory)-1]
	fmt.Printf("%d checks passed. Memory was %.1f MB halfway and %.1f MB at the end.\n", checks, half, end)
	if end > half*1.25+2 {
		check(fmt.Errorf("memory is still growing"))
	}
}
