package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"stockexchange/internal/wal"
)

// StoreOptions says where the exchange is saved and how to recover it.
type StoreOptions struct {
	Dir          string
	SegmentBytes int64
	WrapFile     func(wal.File) wal.File // for tests
	// KeepLog stops old log files and snapshots from being deleted.
	KeepLog bool

	// HistorySeq is the last command that history has safely stored, or nil
	// if there is no history. Records after it are never deleted.
	HistorySeq func() uint64
	// CatchUp receives every change that history missed.
	CatchUp func(Update) error

	Logger *slog.Logger
}

// Store is the exchange's data folder: the log plus snapshots.
type Store struct {
	opts StoreOptions
	dir  string
	log  *wal.Log
}

// Recovery says what OpenStore had to do.
type Recovery struct {
	SnapshotSeq uint64 // 0 means it started from an empty exchange
	Replayed    uint64 // commands applied again
	CaughtUp    uint64 // commands passed on to history
	TornBytes   int64  // size of an incomplete last record that was removed
}

// OpenStore rebuilds the state from the newest usable snapshot and the log.
func OpenStore(opts StoreOptions) (*Store, *State, Recovery, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Store{opts: opts, dir: filepath.Join(opts.Dir, "log")}
	var rec Recovery

	historySeq := ^uint64(0)
	if opts.HistorySeq != nil {
		historySeq = opts.HistorySeq()
	}
	snaps, err := wal.Snapshots(s.dir)
	if err != nil {
		return nil, nil, rec, err
	}

	// History can only be brought up to date by replaying from a state it has
	// already seen, so the snapshot must not be newer than history.
	state := NewState()
	found := false
	for i := len(snaps) - 1; i >= 0 && !found; i-- {
		if snaps[i] <= historySeq {
			state, found = s.tryRestore(snaps[i], state)
		}
	}
	firstKept, err := wal.FirstRecord(s.dir)
	if err != nil {
		return nil, nil, rec, err
	}
	if !found && firstKept > 1 {
		// The start of the log is gone and no snapshot is old enough. That
		// means history was deleted. Balances are still complete.
		for i := 0; i < len(snaps) && !found; i++ {
			state, found = s.tryRestore(snaps[i], state)
		}
		if !found {
			return nil, nil, rec, fmt.Errorf("%w: the log starts at record %d and no snapshot covers what came before", wal.ErrDamaged, firstKept)
		}
		opts.Logger.Warn("history is older than the oldest snapshot, so some past trades will be missing from it",
			"history", historySeq, "snapshot", state.Seq())
	}
	rec.SnapshotSeq = state.Seq()

	from := state.Seq()
	if firstKept > from+1 {
		return nil, nil, rec, fmt.Errorf("%w: records %d to %d are missing", wal.ErrDamaged, from+1, firstKept-1)
	}
	s.log, err = wal.Open(s.dir, from+1, wal.Options{SegmentBytes: opts.SegmentBytes, WrapFile: opts.WrapFile}, func(r wal.Record) error {
		if r.Seq <= from {
			return nil
		}
		cmd, ts, err := decode(r.Data)
		if err != nil {
			return err
		}
		_, u := state.Apply(r.Seq, ts, cmd)
		rec.Replayed++
		if opts.CatchUp != nil && r.Seq > historySeq {
			rec.CaughtUp++
			return opts.CatchUp(u)
		}
		return nil
	})
	if err != nil {
		return nil, nil, rec, err
	}
	rec.TornBytes = s.log.TornBytes
	fail := func(err error) (*Store, *State, Recovery, error) {
		return nil, nil, rec, errors.Join(err, s.log.Close())
	}
	if s.log.Last() != state.Seq() {
		return fail(fmt.Errorf("%w: the log ends at record %d, but a snapshot has %d", wal.ErrDamaged, s.log.Last(), state.Seq()))
	}
	if opts.HistorySeq != nil && historySeq > state.Seq() {
		return fail(fmt.Errorf("history has seen record %d, but the log ends at %d, so they do not belong together", historySeq, state.Seq()))
	}
	if err := state.Check(); err != nil {
		return fail(fmt.Errorf("recovered state is not consistent: %w", err))
	}
	return s, state, rec, nil
}

func (s *Store) tryRestore(seq uint64, fallback *State) (*State, bool) {
	b, err := wal.ReadSnapshot(s.dir, seq)
	if err == nil {
		var snap Snapshot
		if snap, err = DecodeSnapshot(b); err == nil {
			var state *State
			if state, err = snap.Restore(); err == nil {
				return state, true
			}
		}
	}
	s.opts.Logger.Warn("skipping a snapshot that cannot be used", "seq", seq, "error", err)
	return fallback, false
}

// Append saves records to disk. It makes Store usable as the engine's Log.
func (s *Store) Append(records []wal.Record) error {
	err := s.log.Append(records)
	if err != nil {
		s.opts.Logger.Error("saving to disk failed, no more orders will be accepted", "error", err)
	}
	return err
}

// SaveSnapshot writes a snapshot and removes files nobody needs any more.
func (s *Store) SaveSnapshot(snap Snapshot) {
	b, err := snap.Encode()
	if err == nil {
		err = wal.WriteSnapshot(s.dir, snap.Seq, b)
	}
	if err == nil && !s.opts.KeepLog {
		err = s.prune()
	}
	if err != nil {
		// The log is still complete, so this is not fatal.
		s.opts.Logger.Error("snapshot failed", "seq", snap.Seq, "error", err)
	}
}

// prune keeps the two newest snapshots, in case one is damaged, plus the
// newest one that history has fully passed. Then it deletes log files from
// before the oldest snapshot it kept.
func (s *Store) prune() error {
	snaps, err := wal.Snapshots(s.dir)
	if err != nil || len(snaps) < 2 {
		return err
	}
	keep := len(snaps) - 2
	if s.opts.HistorySeq != nil {
		history := s.opts.HistorySeq()
		for keep > 0 && snaps[keep] > history {
			keep--
		}
		if snaps[keep] > history {
			return nil // history still needs everything
		}
	}
	for _, seq := range snaps[:keep] {
		if err := wal.RemoveSnapshot(s.dir, seq); err != nil {
			return err
		}
	}
	return s.log.Prune(snaps[keep])
}

// Close closes the log and unlocks the folder.
func (s *Store) Close() error { return s.log.Close() }
