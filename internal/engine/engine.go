package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"stockexchange/internal/wal"
)

var (
	// ErrBusy means the queue is full. The command was not accepted.
	ErrBusy = errors.New("exchange is busy, try again")
	// ErrHalted means saving to disk failed, so no more orders are accepted.
	ErrHalted = errors.New("exchange has stopped accepting orders because saving to disk failed")
	// ErrClosed means the exchange is shutting down.
	ErrClosed = errors.New("exchange is shutting down")
	// ErrUnknown means nobody waited for the answer. The command may or may
	// not have happened. Sending it again with the same client order ID is safe.
	ErrUnknown = errors.New("no answer in time, send the same client order ID again to find out")
)

// Log saves records. When Append returns nil they must be safely on disk.
type Log interface {
	Append(records []wal.Record) error
}

// Config sets up an Engine. Only State is required.
type Config struct {
	State *State
	Log   Log // nil keeps everything in memory only

	QueueSize int // commands that may wait, default 4096
	MaxBatch  int // commands saved with one disk sync, default 512

	// Publish receives the changes from each batch, on the engine goroutine.
	// It must return quickly and never wait.
	Publish func([]Update)
	// Overloaded can refuse new work, for example when history is far behind.
	Overloaded func() bool
	// SaveSnapshot is called on its own goroutine about every SnapshotEvery
	// commands, and never twice at once.
	SaveSnapshot  func(Snapshot)
	SnapshotEvery uint64

	Now func() int64 // milliseconds, only used to stamp commands
}

type reply struct {
	result Result
	err    error
}

type request struct {
	ctx   context.Context
	cmd   Command
	read  func(*State) // when set, this is a read and cmd is unused
	reply chan reply
}

// Engine runs a State on a single goroutine.
type Engine struct {
	cfg   Config
	state *State
	queue chan request
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once

	halted   atomic.Bool
	seq      atomic.Uint64
	batches  atomic.Uint64
	saving   atomic.Bool
	saves    sync.WaitGroup
	lastSave uint64

	// Reused between batches.
	batch   []request
	records []wal.Record
	replies []reply
	updates []Update
}

// Start runs the engine until Close.
func Start(cfg Config) *Engine {
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 4096
	}
	if cfg.MaxBatch <= 0 {
		cfg.MaxBatch = 512
	}
	if cfg.Now == nil {
		cfg.Now = func() int64 { return time.Now().UnixMilli() }
	}
	e := &Engine{
		cfg: cfg, state: cfg.State, queue: make(chan request, cfg.QueueSize),
		stop: make(chan struct{}), done: make(chan struct{}), lastSave: cfg.State.Seq(),
	}
	e.seq.Store(cfg.State.Seq())
	go e.run()
	return e
}

// Submit sends a command and waits for its answer. It never waits for space
// in the queue. A nil error means the command is safely on disk, even if the
// Result says it was rejected.
func (e *Engine) Submit(ctx context.Context, c Command) (Result, error) {
	if err := c.Validate(); err != nil {
		return Result{}, err
	}
	if e.halted.Load() {
		return Result{}, ErrHalted
	}
	if e.cfg.Overloaded != nil && e.cfg.Overloaded() {
		return Result{}, ErrBusy
	}
	return e.send(ctx, request{cmd: c})
}

// Read runs fn on the engine goroutine, where it can safely look at the
// state. fn must be quick, must not change anything, and must copy what it
// needs.
func (e *Engine) Read(ctx context.Context, fn func(*State)) error {
	_, err := e.send(ctx, request{read: fn})
	return err
}

func (e *Engine) send(ctx context.Context, r request) (Result, error) {
	r.ctx = ctx
	r.reply = make(chan reply, 1)
	select {
	case <-e.stop:
		return Result{}, ErrClosed
	default:
	}
	select {
	case e.queue <- r:
	default:
		return Result{}, ErrBusy
	}
	select {
	case a := <-r.reply:
		return a.result, a.err
	case <-ctx.Done():
		return Result{}, fmt.Errorf("%w (%w)", ErrUnknown, ctx.Err())
	case <-e.done:
		// The answer may have been sent just before the engine finished.
		select {
		case a := <-r.reply:
			return a.result, a.err
		default:
			return Result{}, ErrClosed
		}
	}
}

func (e *Engine) run() {
	defer close(e.done)
	for {
		select {
		case r := <-e.queue:
			e.process(r)
		case <-e.stop:
			for {
				select {
				case r := <-e.queue:
					e.process(r)
				default:
					return
				}
			}
		}
	}
}

// process takes everything already waiting, up to MaxBatch, and handles it
// with a single disk sync. While one batch is being saved the next one builds
// up, so batches grow by themselves when the exchange is busy.
func (e *Engine) process(first request) {
	e.batch = append(e.batch[:0], first)
	for len(e.batch) < e.cfg.MaxBatch {
		select {
		case r := <-e.queue:
			e.batch = append(e.batch, r)
			continue
		default:
		}
		break
	}
	e.commit()
	clear(e.batch) // let finished requests be freed
}

func (e *Engine) commit() {
	now := max(e.cfg.Now(), e.state.Time()) // time never goes backwards
	e.records = e.records[:0]
	e.replies = append(e.replies[:0], make([]reply, len(e.batch))...)
	e.updates = nil
	seq := e.state.Seq()

	// 1. Save every command in the batch, with one sync.
	for i, r := range e.batch {
		if r.read != nil {
			continue
		}
		if r.ctx.Err() != nil {
			// Nobody is waiting any more, and nothing has happened yet.
			e.replies[i].err = r.ctx.Err()
			continue
		}
		seq++
		e.records = append(e.records, wal.Record{Seq: seq, Data: r.cmd.encode(now)})
	}
	if len(e.records) > 0 && !e.halted.Load() && e.cfg.Log != nil {
		if err := e.cfg.Log.Append(e.records); err != nil {
			e.halted.Store(true)
		}
	}
	halted := e.halted.Load()

	// 2. Apply them, in the same order.
	for i, r := range e.batch {
		switch {
		case r.read != nil:
			r.read(e.state)
		case e.replies[i].err != nil:
		case halted:
			e.replies[i].err = ErrHalted
		default:
			var u Update
			e.replies[i].result, u = e.state.Apply(e.state.Seq()+1, now, r.cmd)
			e.updates = append(e.updates, u)
		}
	}
	e.seq.Store(e.state.Seq())
	e.batches.Add(1)

	// 3. Tell the live feed and history, then answer.
	if len(e.updates) > 0 && e.cfg.Publish != nil {
		e.cfg.Publish(e.updates)
	}
	for i, r := range e.batch {
		r.reply <- e.replies[i]
	}
	e.maybeSnapshot()
}

func (e *Engine) maybeSnapshot() {
	if e.cfg.SaveSnapshot == nil || e.cfg.SnapshotEvery == 0 || e.halted.Load() ||
		e.state.Seq()-e.lastSave < e.cfg.SnapshotEvery || !e.saving.CompareAndSwap(false, true) {
		return
	}
	e.lastSave = e.state.Seq()
	snap := e.state.Snapshot()
	e.saves.Add(1)
	go func() {
		defer e.saves.Done()
		defer e.saving.Store(false)
		e.cfg.SaveSnapshot(snap)
	}()
}

// Close finishes what is queued, saves a last snapshot and stops.
func (e *Engine) Close() {
	e.once.Do(func() {
		close(e.stop)
		<-e.done
		e.saves.Wait()
		if e.cfg.SaveSnapshot != nil && !e.halted.Load() && e.state.Seq() > e.lastSave {
			e.cfg.SaveSnapshot(e.state.Snapshot())
		}
	})
	<-e.done
}

// Halted reports whether a disk failure stopped trading.
func (e *Engine) Halted() bool { return e.halted.Load() }

// Seq is the number of the last command applied.
func (e *Engine) Seq() uint64 { return e.seq.Load() }

// Batches counts batches so far. Seq divided by Batches is the average size.
func (e *Engine) Batches() uint64 { return e.batches.Load() }
