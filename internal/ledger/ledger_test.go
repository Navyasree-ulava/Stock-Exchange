package ledger

import (
	"errors"
	"math"
	"testing"
)

func newLedger(t *testing.T) *Ledger {
	t.Helper()
	l := New(1)
	for id, start := range map[uint64][2]int64{1: {1000, 0}, 2: {0, 50}} {
		if err := l.Open(id, start[0], []int64{start[1]}); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func want(t *testing.T, l *Ledger, id uint64, cash, shares Balance) {
	t.Helper()
	a, _ := l.Get(id)
	if a.Cash != cash || a.Shares[0] != shares {
		t.Fatalf("account %d has cash %+v shares %+v, want %+v %+v", id, a.Cash, a.Shares[0], cash, shares)
	}
	if err := l.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestBetterPriceIsRefundedAtOnce(t *testing.T) {
	l := newLedger(t)
	if err := errors.Join(l.LockCash(1, 1000), l.LockShares(2, 0, 10)); err != nil {
		t.Fatal(err)
	}
	// Reserved 100 each for 10 shares, bought 4 of them at 98.
	if err := l.Settle(Trade{Buyer: 1, Seller: 2, Qty: 4, Price: 98, LockedPrice: 100}); err != nil {
		t.Fatal(err)
	}
	want(t, l, 1, Balance{Free: 8, Locked: 600}, Balance{Free: 4})
	want(t, l, 2, Balance{Free: 392}, Balance{Free: 40, Locked: 6})
}

func TestFailedOperationsChangeNothing(t *testing.T) {
	l := newLedger(t)
	l.LockShares(2, 0, 5)
	for name, tc := range map[string]struct {
		got, want error
	}{
		"lock too much cash":     {l.LockCash(1, 1001), ErrNoCash},
		"lock negative cash":     {l.LockCash(1, -1), ErrBadAmount},
		"unlock what is free":    {l.UnlockCash(1, 1), ErrNoCash},
		"lock too many shares":   {l.LockShares(2, 0, 46), ErrNoShares},
		"unlock too many shares": {l.UnlockShares(2, 0, 6), ErrNoShares},
		"unknown account":        {l.LockCash(9, 1), ErrNoAccount},
		"open twice":             {l.Open(1, 5, []int64{5}), ErrAccountExists},
		"sell unlocked shares":   {l.Settle(Trade{Buyer: 1, Seller: 2, Qty: 6, Price: 1}), ErrNoShares},
		"buy without cash":       {l.Settle(Trade{Buyer: 1, Seller: 2, Qty: 5, Price: 201}), ErrNoCash},
		"buy without a lock":     {l.Settle(Trade{Buyer: 1, Seller: 2, Qty: 5, Price: 1, LockedPrice: 1}), ErrNoCash},
		"cost overflows":         {l.Settle(Trade{Buyer: 1, Seller: 2, Qty: 5, Price: math.MaxInt64 / 2}), ErrOverflow},
		"issued cash overflows":  {l.Open(3, math.MaxInt64, []int64{0}), ErrOverflow},
	} {
		if !errors.Is(tc.got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, tc.got, tc.want)
		}
	}
	want(t, l, 1, Balance{Free: 1000}, Balance{})
	want(t, l, 2, Balance{}, Balance{Free: 45, Locked: 5})
}

func TestMul(t *testing.T) {
	if n, err := Mul(1<<31, 1<<31); err != nil || n != 1<<62 {
		t.Fatal(n, err)
	}
	if _, err := Mul(1<<32, 1<<31); !errors.Is(err, ErrOverflow) {
		t.Fatal("expected overflow")
	}
}
