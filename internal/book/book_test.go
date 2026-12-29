package book

import (
	"reflect"
	"testing"
)

const (
	ravi uint64 = iota + 1
	sara
	me
	other
)

func limit(id, acct uint64, s Side, price, qty int64) Incoming {
	return Incoming{ID: id, Account: acct, Side: s, Type: Limit, Price: price, Qty: qty}
}

func market(id, acct uint64, s Side, qty, budget int64) Incoming {
	return Incoming{ID: id, Account: acct, Side: s, Type: Market, Qty: qty, Budget: budget}
}

func wantFills(t *testing.T, got Result, want ...Fill) {
	t.Helper()
	if len(got.Fills) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got.Fills, want) {
		t.Fatalf("fills\n got %+v\nwant %+v", got.Fills, want)
	}
}

func wantSplit(t *testing.T, got Result, filled, resting, cancelled int64, why CancelReason) {
	t.Helper()
	if got.Filled != filled || got.Resting != resting || got.Cancelled != cancelled || got.Reason != why {
		t.Fatalf("got filled %d resting %d cancelled %d reason %q, want %d %d %d %q",
			got.Filled, got.Resting, got.Cancelled, got.Reason, filled, resting, cancelled, why)
	}
}

// The worked example from the project brief, in paise.
func TestRaviAndSara(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Sell, 9800, 5))
	b.Submit(limit(2, sara, Sell, 9900, 10))

	res := b.Submit(limit(3, me, Buy, 10000, 8))

	wantFills(t, res, Fill{1, ravi, 9800, 5}, Fill{2, sara, 9900, 3})
	wantSplit(t, res, 8, 0, 0, NotCancelled)
	var paid int64
	for _, f := range res.Fills {
		paid += f.Price * f.Qty
	}
	if paid != 78700 {
		t.Fatalf("paid %d paise, want 78700", paid)
	}
	if o, ok := b.Get(2); !ok || o.Qty != 7 {
		t.Fatalf("Sara has %+v waiting, want 7", o)
	}
	if b.Len() != 1 {
		t.Fatalf("%d orders waiting, want 1", b.Len())
	}
}

func TestBestPriceFirst(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Sell, 102, 1))
	b.Submit(limit(2, ravi, Sell, 100, 1))
	b.Submit(limit(3, ravi, Sell, 101, 1))
	wantFills(t, b.Submit(limit(4, me, Buy, 102, 3)),
		Fill{2, ravi, 100, 1}, Fill{3, ravi, 101, 1}, Fill{1, ravi, 102, 1})

	b.Submit(limit(5, ravi, Buy, 90, 1))
	b.Submit(limit(6, ravi, Buy, 92, 1))
	b.Submit(limit(7, ravi, Buy, 91, 1))
	wantFills(t, b.Submit(limit(8, me, Sell, 90, 3)),
		Fill{6, ravi, 92, 1}, Fill{7, ravi, 91, 1}, Fill{5, ravi, 90, 1})
}

func TestSamePriceFirstComeFirstServed(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Sell, 100, 2))
	b.Submit(limit(2, sara, Sell, 100, 2))
	b.Submit(limit(3, other, Sell, 100, 2))
	wantFills(t, b.Submit(limit(4, me, Buy, 100, 3)), Fill{1, ravi, 100, 2}, Fill{2, sara, 100, 1})
	// Sara was partly filled and must keep her place in front of the third seller.
	wantFills(t, b.Submit(limit(5, me, Buy, 100, 3)), Fill{2, sara, 100, 1}, Fill{3, other, 100, 2})
}

func TestPartialFillLeavesTheRestWaiting(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Sell, 100, 6))
	res := b.Submit(limit(2, me, Buy, 100, 10))
	wantSplit(t, res, 6, 4, 0, NotCancelled)
	if p, _ := b.Best(Buy); p != 100 || b.QtyAt(Buy, 100) != 4 {
		t.Fatalf("best bid %d with %d, want 100 with 4", p, b.QtyAt(Buy, 100))
	}
	if _, ok := b.Best(Sell); ok {
		t.Fatal("asks should be empty")
	}
}

func TestLimitDoesNotTradeAtAWorsePrice(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Sell, 101, 5))
	wantSplit(t, b.Submit(limit(2, me, Buy, 100, 5)), 0, 5, 0, NotCancelled)
	b.Submit(limit(3, ravi, Buy, 99, 5))
	wantSplit(t, b.Submit(limit(4, other, Sell, 101, 5)), 0, 5, 0, NotCancelled)
}

func TestMarketOrders(t *testing.T) {
	t.Run("cancels what it cannot fill", func(t *testing.T) {
		b := New()
		b.Submit(limit(1, ravi, Buy, 100, 3))
		wantSplit(t, b.Submit(market(2, me, Sell, 5, 0)), 3, 0, 2, NoLiquidity)
		if b.Len() != 0 {
			t.Fatal("a market order must never wait in the book")
		}
	})
	t.Run("empty book", func(t *testing.T) {
		wantSplit(t, New().Submit(market(1, me, Buy, 5, 1000)), 0, 0, 5, NoLiquidity)
	})
	t.Run("buy stops when cash runs out", func(t *testing.T) {
		b := New()
		b.Submit(limit(1, ravi, Sell, 100, 3))
		b.Submit(limit(2, ravi, Sell, 110, 3))
		res := b.Submit(market(3, me, Buy, 6, 525))
		wantFills(t, res, Fill{1, ravi, 100, 3}, Fill{2, ravi, 110, 2})
		wantSplit(t, res, 5, 0, 1, OutOfCash)
	})
	t.Run("buy with exactly enough cash", func(t *testing.T) {
		b := New()
		b.Submit(limit(1, ravi, Sell, 100, 3))
		wantSplit(t, b.Submit(market(2, me, Buy, 3, 300)), 3, 0, 0, NotCancelled)
	})
	t.Run("buy with less cash than one share", func(t *testing.T) {
		b := New()
		b.Submit(limit(1, ravi, Sell, 100, 3))
		wantSplit(t, b.Submit(market(2, me, Buy, 3, 99)), 0, 0, 3, OutOfCash)
	})
}

func TestSelfTradeStopsAndCancelsTheRest(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Sell, 100, 2))
	b.Submit(limit(2, me, Sell, 101, 2))
	b.Submit(limit(3, ravi, Sell, 102, 2))
	res := b.Submit(limit(4, me, Buy, 102, 6))
	wantFills(t, res, Fill{1, ravi, 100, 2})
	wantSplit(t, res, 2, 0, 4, SelfTrade)
	if _, ok := b.Get(2); !ok {
		t.Fatal("my older waiting order must stay")
	}
	if _, ok := b.Get(4); ok {
		t.Fatal("the new order must not wait")
	}
	wantSplit(t, b.Submit(market(5, me, Buy, 1, 1000)), 0, 0, 1, SelfTrade)
}

func TestCancel(t *testing.T) {
	b := New()
	b.Submit(limit(1, ravi, Buy, 100, 1))
	b.Submit(limit(2, sara, Buy, 100, 2))
	b.Submit(limit(3, other, Buy, 100, 3))
	b.Submit(limit(4, other, Buy, 99, 3))

	if o, ok := b.Cancel(2); !ok || o.Qty != 2 || o.Account != sara {
		t.Fatalf("cancel returned %+v %v", o, ok)
	}
	if _, ok := b.Cancel(2); ok {
		t.Fatal("cancelling twice must fail")
	}
	if _, ok := b.Cancel(77); ok {
		t.Fatal("cancelling an unknown order must fail")
	}
	if q := b.QtyAt(Buy, 100); q != 4 {
		t.Fatalf("quantity at 100 is %d, want 4", q)
	}
	b.Cancel(4) // removes a level that is not the best
	wantFills(t, b.Submit(limit(5, me, Sell, 99, 4)), Fill{1, ravi, 100, 1}, Fill{3, other, 100, 3})
	if b.Len() != 0 || len(b.Depth(Buy, 0)) != 0 {
		t.Fatal("book should be empty")
	}
}

func TestDepthIsBestFirst(t *testing.T) {
	b := New()
	for i, p := range []int64{98, 100, 99, 100} {
		b.Submit(limit(uint64(i+1), ravi, Buy, p, 2))
	}
	want := []Level{{100, 4, 2}, {99, 2, 1}}
	if got := b.Depth(Buy, 2); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}
