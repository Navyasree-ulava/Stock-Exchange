package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stockexchange/internal/book"
	"stockexchange/internal/wal"
)

var ctx = context.Background()

func mustSubmit(t *testing.T, e *Engine, c Command) Result {
	t.Helper()
	r, err := e.Submit(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func check(t *testing.T, e *Engine) {
	t.Helper()
	var problem error
	if err := e.Read(ctx, func(s *State) { problem = s.Check() }); err != nil {
		t.Fatal(err)
	}
	if problem != nil {
		t.Fatal(problem)
	}
}

func TestFiftyGoroutinesCannotSpendTheSameMoneyTwice(t *testing.T) {
	e := Start(Config{State: NewState()})
	defer e.Close()
	// The buyer can afford exactly 100 shares at 10, but 50 goroutines
	// together ask for 500.
	mustSubmit(t, e, Command{Kind: OpenAccount, Account: 1, Cash: 1000, Shares: shares(0)})
	mustSubmit(t, e, Command{Kind: OpenAccount, Account: 2, Cash: 0, Shares: shares(10_000)})
	mustSubmit(t, e, Command{Kind: PlaceOrder, Account: 2, ClientID: "s", Side: book.Sell, Type: book.Limit, Price: 10, Qty: 10_000})
	var bought atomic.Int64
	var wg sync.WaitGroup
	for g := range 50 {
		wg.Go(func() {
			for i := range 10 {
				r, err := e.Submit(ctx, Command{Kind: PlaceOrder, Account: 1, ClientID: fmt.Sprintf("%d-%d", g, i),
					Side: book.Buy, Type: book.Limit, Price: 10, Qty: 1})
				if err != nil {
					t.Error(err)
				}
				bought.Add(r.Order.Filled)
			}
		})
	}
	wg.Wait()
	if bought.Load() != 100 {
		t.Fatalf("bought %d shares, want exactly 100", bought.Load())
	}
	check(t, e)
}

func TestSameOrderFromManyGoroutinesIsCreatedOnce(t *testing.T) {
	e := Start(Config{State: NewState()})
	defer e.Close()
	mustSubmit(t, e, Command{Kind: OpenAccount, Account: 1, Cash: 1000, Shares: shares(0)})
	var created atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			r, err := e.Submit(ctx, Command{Kind: PlaceOrder, Account: 1, ClientID: "x", Side: book.Buy, Type: book.Limit, Price: 10, Qty: 1})
			if err != nil || r.Order.ID != 1 {
				t.Error(r, err)
			}
			if !r.Duplicate {
				created.Add(1)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatalf("created %d orders", created.Load())
	}
}

// slowLog says when it is saving, and then blocks until it is told to go on.
type slowLog struct{ saving, release chan struct{} }

func (l slowLog) Append([]wal.Record) error {
	select {
	case l.saving <- struct{}{}:
	default:
	}
	<-l.release
	return nil
}

func TestFullQueueSaysBusyAtOnce(t *testing.T) {
	l := slowLog{make(chan struct{}, 1), make(chan struct{})}
	e := Start(Config{State: NewState(), Log: l, QueueSize: 4, MaxBatch: 1})
	var wg sync.WaitGroup
	var busy atomic.Int64
	wg.Go(func() {
		if _, err := e.Submit(ctx, Command{Kind: OpenAccount, Account: 100, Shares: shares(0)}); err != nil {
			t.Error(err)
		}
	})
	<-l.saving // from here on the engine is stuck and the queue is empty
	for i := range 20 {
		wg.Go(func() {
			_, err := e.Submit(ctx, Command{Kind: OpenAccount, Account: uint64(i + 1), Shares: shares(0)})
			if errors.Is(err, ErrBusy) {
				busy.Add(1)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	// 4 fit in the queue, so 16 must be refused straight away.
	deadline := time.Now().Add(5 * time.Second)
	for busy.Load() < 16 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := busy.Load(); n != 16 {
		t.Errorf("%d were busy, want 16", n)
	}
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := e.Submit(short, Command{Kind: OpenAccount, Account: 99, Shares: shares(0)}); !errors.Is(err, ErrBusy) {
		t.Errorf("got %v, want ErrBusy", err)
	}
	close(l.release)
	wg.Wait()
	e.Close()
	if _, err := e.Submit(ctx, Command{Kind: OpenAccount, Account: 50, Shares: shares(0)}); !errors.Is(err, ErrClosed) {
		t.Errorf("got %v, want ErrClosed", err)
	}
}

type failingFile struct {
	wal.File
	fail *atomic.Bool
}

func (f failingFile) Sync() error {
	if f.fail.Load() {
		return errors.New("disk error")
	}
	return f.File.Sync()
}

func TestDiskFailureStopsOrders(t *testing.T) {
	dir := t.TempDir()
	var fail atomic.Bool
	store, state, _, err := OpenStore(StoreOptions{Dir: dir, WrapFile: func(f wal.File) wal.File { return failingFile{f, &fail} }})
	if err != nil {
		t.Fatal(err)
	}
	e := Start(Config{State: state, Log: store})
	mustSubmit(t, e, Command{Kind: OpenAccount, Account: 1, Cash: 100, Shares: shares(0)})
	fail.Store(true)
	order := Command{Kind: PlaceOrder, Account: 1, ClientID: "a", Side: book.Buy, Type: book.Limit, Price: 1, Qty: 1}
	if _, err := e.Submit(ctx, order); !errors.Is(err, ErrHalted) {
		t.Fatalf("got %v, want ErrHalted", err)
	}
	fail.Store(false)
	if _, err := e.Submit(ctx, order); !errors.Is(err, ErrHalted) {
		t.Fatalf("got %v, want it to stay stopped", err)
	}
	if !e.Halted() || e.Seq() != 1 {
		t.Fatalf("halted %v at %d", e.Halted(), e.Seq())
	}
	check(t, e) // reading still works
	e.Close()
	store.Close()
}

// fillStore runs random orders through a real engine and data folder.
func fillStore(t *testing.T, opts StoreOptions, actions int, every uint64) string {
	t.Helper()
	store, state, _, err := OpenStore(opts)
	if err != nil {
		t.Fatal(err)
	}
	e := Start(Config{State: state, Log: store, SaveSnapshot: store.SaveSnapshot, SnapshotEvery: every})
	const accounts = 10
	for id := uint64(1); id <= accounts; id++ {
		mustSubmit(t, e, Command{Kind: OpenAccount, Account: id, Cash: 50_000, Shares: shares(200)})
	}
	var wg sync.WaitGroup
	for g := range 50 { // many at once, so that they share disk syncs
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(g), 1))
			for i := range actions / 50 {
				ids := []book.Resting{{ID: uint64(1 + rng.IntN(actions)), Account: uint64(1 + rng.IntN(accounts))}}
				if _, err := e.Submit(ctx, randomCommand(rng, g*1_000_000+i, accounts, nil, ids)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	e.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return state.Hash()
}

func reopen(t *testing.T, opts StoreOptions) (string, Recovery) {
	t.Helper()
	store, state, rec, err := OpenStore(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return state.Hash(), rec
}

func TestReplayAndSnapshotsGiveTheSameState(t *testing.T) {
	t.Parallel()
	opts := StoreOptions{Dir: t.TempDir(), KeepLog: true, SegmentBytes: 20_000}
	live := fillStore(t, opts, 10_000, 1500)

	snaps, _ := wal.Snapshots(filepath.Join(opts.Dir, "log"))
	if len(snaps) < 3 {
		t.Fatalf("only %d snapshots", len(snaps))
	}
	// Remove the newest snapshot each time. In the end nothing is left and
	// the whole log is replayed from the start, twice.
	for i := len(snaps); i >= -1; i-- {
		hash, rec := reopen(t, opts)
		if hash != live {
			t.Fatalf("state after recovery from snapshot %d is different", rec.SnapshotSeq)
		}
		if i > 0 {
			if rec.SnapshotSeq != snaps[i-1] {
				t.Fatalf("used snapshot %d, want %d", rec.SnapshotSeq, snaps[i-1])
			}
			wal.RemoveSnapshot(filepath.Join(opts.Dir, "log"), snaps[i-1])
		} else if rec.SnapshotSeq != 0 || rec.Replayed < 10_000 {
			t.Fatalf("expected a full replay, got %+v", rec)
		}
	}
}

func TestRecoveryWithPrunedLogAndDamagedSnapshot(t *testing.T) {
	t.Parallel()
	opts := StoreOptions{Dir: t.TempDir(), SegmentBytes: 20_000}
	live := fillStore(t, opts, 10_000, 1500)
	dir := filepath.Join(opts.Dir, "log")
	if first, _ := wal.FirstRecord(dir); first == 1 {
		t.Fatal("old log files were not deleted")
	}
	snaps, _ := wal.Snapshots(dir)
	if len(snaps) != 2 {
		t.Fatalf("kept %d snapshots, want 2", len(snaps))
	}
	newest := filepath.Join(dir, fmt.Sprintf("snap-%020d.json", snaps[1]))
	b, _ := os.ReadFile(newest)
	b[len(b)/2] ^= 1
	os.WriteFile(newest, b, 0o644)
	hash, rec := reopen(t, opts)
	if hash != live || rec.SnapshotSeq != snaps[0] {
		t.Fatalf("recovered from %d, same state %v", rec.SnapshotSeq, hash == live)
	}
	wal.RemoveSnapshot(dir, snaps[0])
	if _, _, _, err := OpenStore(opts); !errors.Is(err, wal.ErrDamaged) {
		t.Fatalf("got %v, want ErrDamaged when no snapshot covers the missing part", err)
	}
}

func TestLogIsKeptUntilHistoryHasIt(t *testing.T) {
	t.Parallel()
	// History is empty when the exchange starts and then gets stuck at 700.
	const stuck = 700
	var started atomic.Bool
	opts := StoreOptions{Dir: t.TempDir(), SegmentBytes: 20_000, HistorySeq: func() uint64 {
		if started.Swap(true) {
			return stuck
		}
		return 0
	}}
	fillStore(t, opts, 5_000, 500)

	next := uint64(stuck + 1)
	opts.CatchUp = func(u Update) error {
		if u.Seq != next {
			return fmt.Errorf("history got %d, want %d", u.Seq, next)
		}
		next++
		return nil
	}
	_, rec := reopen(t, opts)
	if rec.SnapshotSeq > stuck || next <= 5_000 || rec.CaughtUp != next-stuck-1 {
		t.Fatalf("%+v, next %d", rec, next)
	}
}

func TestHistoryAheadOfTheLogIsRefused(t *testing.T) {
	opts := StoreOptions{Dir: t.TempDir(), HistorySeq: func() uint64 { return 5 }}
	if _, _, _, err := OpenStore(opts); err == nil {
		t.Fatal("expected an error")
	}
}
