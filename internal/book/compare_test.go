package book

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
)

// slowBook is deliberately simple. It keeps orders in arrival order and scans
// all of them to find each match. It exists only to check the real book.
type slowBook struct{ orders []Resting }

func (b *slowBook) best(s Side) int {
	best := -1
	for i, o := range b.orders {
		if o.Side != s {
			continue
		}
		if best < 0 || (s == Sell && o.Price < b.orders[best].Price) || (s == Buy && o.Price > b.orders[best].Price) {
			best = i // a strict comparison keeps the earliest order at each price
		}
	}
	return best
}

func (b *slowBook) delete(i int) { b.orders = append(b.orders[:i:i], b.orders[i+1:]...) }

// submit trades one share at a time, which leaves very little to get wrong.
func (b *slowBook) submit(in Incoming) Result {
	var res Result
	left, cash := in.Qty, in.Budget
	for left > 0 {
		i := b.best(in.Side.Opposite())
		if i < 0 {
			break
		}
		m := b.orders[i]
		if in.Type == Limit && in.Side == Buy && m.Price > in.Price {
			break
		}
		if in.Type == Limit && in.Side == Sell && m.Price < in.Price {
			break
		}
		if m.Account == in.Account {
			res.Reason = SelfTrade
			break
		}
		if in.Type == Market && in.Side == Buy {
			if cash < m.Price {
				res.Reason = OutOfCash
				break
			}
			cash -= m.Price
		}
		if n := len(res.Fills); n > 0 && res.Fills[n-1].MakerID == m.ID {
			res.Fills[n-1].Qty++
		} else {
			res.Fills = append(res.Fills, Fill{m.ID, m.Account, m.Price, 1})
		}
		left--
		res.Filled++
		b.orders[i].Qty--
		if b.orders[i].Qty == 0 {
			b.delete(i)
		}
	}
	switch {
	case left == 0:
	case in.Type == Limit && res.Reason == NotCancelled:
		b.orders = append(b.orders, Resting{in.ID, in.Account, in.Side, in.Price, left})
		res.Resting = left
	default:
		if res.Reason == NotCancelled {
			res.Reason = NoLiquidity
		}
		res.Cancelled = left
	}
	return res
}

func (b *slowBook) cancel(id uint64) (Resting, bool) {
	for i, o := range b.orders {
		if o.ID == id {
			b.delete(i)
			return o, true
		}
	}
	return Resting{}, false
}

func (b *slowBook) sorted(s Side) []Resting {
	c := slowBook{orders: append([]Resting(nil), b.orders...)}
	var out []Resting
	for i := c.best(s); i >= 0; i = c.best(s) {
		out = append(out, c.orders[i])
		c.delete(i)
	}
	return out
}

func TestRealAndSlowMatchersAgree(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			compareMatchers(t, seed, 100_000)
		})
	}
}

func compareMatchers(t *testing.T, seed uint64, actions int) {
	rng := rand.New(rand.NewPCG(seed, 99))
	real, slow := New(), &slowBook{}
	fills, cancels := 0, 0
	reasons := map[CancelReason]int{}
	for i := 1; i <= actions; i++ {
		id := uint64(i)
		// Alternate between a thin book that often empties and a deep one.
		cancelPercent := 55
		if i%10_000 < 2_000 {
			cancelPercent = 15
		}
		if rng.IntN(100) < cancelPercent {
			// Usually an order that is waiting, sometimes one that is gone.
			target := uint64(rng.IntN(i))
			if n := len(slow.orders); n > 0 && rng.IntN(10) > 0 {
				target = slow.orders[rng.IntN(n)].ID
			}
			a, okA := real.Cancel(target)
			b, okB := slow.cancel(target)
			if a != b || okA != okB {
				t.Fatalf("seed %d action %d: cancel %d gave %+v %v, slow gave %+v %v", seed, i, target, a, okA, b, okB)
			}
			if okA {
				cancels++
			}
		} else {
			in := Incoming{
				ID: id, Account: uint64(1 + rng.IntN(8)), Side: Side(1 + rng.IntN(2)),
				Type: Limit, Price: int64(90 + rng.IntN(21)), Qty: int64(1 + rng.IntN(20)),
			}
			if rng.IntN(5) == 0 {
				in.Type, in.Price = Market, 0
				in.Budget = int64(rng.IntN(3000))
			}
			a, b := real.Submit(in), slow.submit(in)
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("seed %d action %d: %+v\nreal %+v\nslow %+v", seed, i, in, a, b)
			}
			if a.Filled+a.Resting+a.Cancelled != in.Qty {
				t.Fatalf("seed %d action %d: quantities do not add up: %+v", seed, i, a)
			}
			fills += len(a.Fills)
			reasons[a.Reason]++
		}
		bid, okBid := real.Best(Buy)
		ask, okAsk := real.Best(Sell)
		if okBid && okAsk && bid >= ask {
			t.Fatalf("seed %d action %d: book is crossed, bid %d ask %d", seed, i, bid, ask)
		}
		if i%500 == 0 || i == actions {
			for _, s := range []Side{Buy, Sell} {
				if a, b := real.Orders(s), slow.sorted(s); !reflect.DeepEqual(a, b) {
					t.Fatalf("seed %d action %d: %s side differs\nreal %+v\nslow %+v", seed, i, s, a, b)
				}
			}
		}
	}
	if fills < 1000 || cancels < 1000 || reasons[SelfTrade] == 0 || reasons[OutOfCash] == 0 || reasons[NoLiquidity] == 0 {
		t.Fatalf("seed %d did not exercise enough: fills %d cancels %d reasons %v", seed, fills, cancels, reasons)
	}
	t.Logf("seed %d: %d actions agree, %d fills, %d cancels, reasons %v", seed, actions, fills, cancels, reasons)
}

func BenchmarkSubmitAndCancel(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 1))
	bk := New()
	b.ReportAllocs()
	for i := 1; b.Loop(); i++ {
		id := uint64(i)
		if i%3 == 0 {
			bk.Cancel(id - uint64(rng.IntN(300)) - 1)
			continue
		}
		bk.Submit(Incoming{ID: id, Account: uint64(rng.IntN(50)), Side: Side(1 + rng.IntN(2)),
			Type: Limit, Price: int64(9900 + rng.IntN(200)), Qty: int64(1 + rng.IntN(50))})
	}
}
