package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"stockexchange/internal/book"
	"stockexchange/internal/ledger"
)

const snapshotVersion = 1

// Snapshot is a full copy of State. It has no maps and every list has a fixed
// order, so equal states always produce identical bytes.
type Snapshot struct {
	Version      int
	Symbols      []string
	Seq          uint64
	Time         int64
	NextOrder    uint64
	NextTrade    uint64
	Last         []int64
	IssuedCash   int64
	IssuedShares []int64
	Accounts     []AccountSnapshot
	Orders       []Order // open orders by ID, which is also their arrival order
}

// AccountSnapshot is one account inside a Snapshot.
type AccountSnapshot struct {
	ID       uint64
	Cash     ledger.Balance
	Shares   []ledger.Balance
	Placed   []Order  // first answers, by order ID
	Finished []string // client order IDs, oldest first
}

// Snapshot copies the state, so it can be written out while trading goes on.
func (s *State) Snapshot() Snapshot {
	cash, shares := s.ledger.Issued()
	snap := Snapshot{
		Version: snapshotVersion, Seq: s.seq, Time: s.time, NextOrder: s.nextOrder, NextTrade: s.nextTrade,
		Last: append([]int64(nil), s.last...), IssuedCash: cash, IssuedShares: shares, Orders: sortedOrders(s.orders),
	}
	for _, sym := range Symbols {
		snap.Symbols = append(snap.Symbols, sym.Name)
	}
	for _, l := range s.ledger.All() {
		a := s.accounts[l.ID]
		placed := make([]Order, 0, len(a.placed))
		for _, o := range a.placed {
			placed = append(placed, o)
		}
		sort.Slice(placed, func(i, j int) bool { return placed[i].ID < placed[j].ID })
		snap.Accounts = append(snap.Accounts, AccountSnapshot{
			ID: l.ID, Cash: l.Cash, Shares: l.Shares, Placed: placed,
			Finished: append([]string{}, a.finished...),
		})
	}
	return snap
}

// Restore rebuilds a state and checks that it makes sense.
func (snap Snapshot) Restore() (*State, error) {
	if snap.Version != snapshotVersion {
		return nil, fmt.Errorf("snapshot version %d is not supported", snap.Version)
	}
	if len(snap.Symbols) > len(Symbols) || len(snap.Last) != len(snap.Symbols) || len(snap.IssuedShares) != len(snap.Symbols) {
		return nil, errors.New("snapshot symbols do not match this program")
	}
	for i, name := range snap.Symbols {
		if Symbols[i].Name != name {
			return nil, fmt.Errorf("snapshot symbol %d is %s, but this program has %s", i, name, Symbols[i].Name)
		}
	}
	s := NewState()
	s.seq, s.time, s.nextOrder, s.nextTrade = snap.Seq, snap.Time, snap.NextOrder, snap.NextTrade
	copy(s.last, snap.Last)
	for _, a := range snap.Accounts {
		// A symbol added since the snapshot starts with nothing.
		shares := make([]ledger.Balance, len(Symbols))
		copy(shares, a.Shares)
		if err := s.ledger.Restore(ledger.Account{ID: a.ID, Cash: a.Cash, Shares: shares}); err != nil {
			return nil, err
		}
		acct := s.addAccount(a.ID)
		for _, o := range a.Placed {
			acct.placed[o.ClientID] = o
		}
		acct.finished = append(acct.finished, a.Finished...)
	}
	for i := range snap.Orders {
		o := snap.Orders[i]
		acct, ok := s.accounts[o.Account]
		if !ok || o.Symbol < 0 || o.Symbol >= len(Symbols) || o.Waiting() <= 0 {
			return nil, fmt.Errorf("snapshot order %d is not valid", o.ID)
		}
		s.orders[o.ID] = &o
		acct.open[o.ID] = &o
		s.books[o.Symbol].Rest(book.Resting{ID: o.ID, Account: o.Account, Side: o.Side, Price: o.Price, Qty: o.Waiting()})
	}
	cash, shares := s.ledger.Issued()
	if cash != snap.IssuedCash {
		return nil, errors.New("snapshot cash does not add up")
	}
	for i, n := range snap.IssuedShares {
		if shares[i] != n {
			return nil, errors.New("snapshot shares do not add up")
		}
	}
	if err := s.Check(); err != nil {
		return nil, fmt.Errorf("snapshot is not consistent: %w", err)
	}
	return s, nil
}

// Encode returns the snapshot as JSON.
func (snap Snapshot) Encode() ([]byte, error) { return json.Marshal(snap) }

// DecodeSnapshot reads what Encode wrote.
func DecodeSnapshot(b []byte) (Snapshot, error) {
	var snap Snapshot
	err := json.Unmarshal(b, &snap)
	return snap, err
}

// Hash is a fingerprint of the whole state, for comparing two of them.
func (s *State) Hash() string {
	b, err := s.Snapshot().Encode()
	must(err)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
