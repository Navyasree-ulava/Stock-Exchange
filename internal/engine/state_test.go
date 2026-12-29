package engine

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"stockexchange/internal/book"
	"stockexchange/internal/ledger"
)

func shares(n int64) []int64 {
	s := make([]int64, len(Symbols))
	for i := range s {
		s[i] = n
	}
	return s
}

// tester applies commands one after another and checks the rules each time.
type tester struct {
	*testing.T
	s *State
	n int
}

func newTester(t *testing.T) *tester { return &tester{T: t, s: NewState()} }

func (t *tester) do(c Command) (Result, Update) {
	t.Helper()
	r, u := t.s.Apply(t.s.Seq()+1, 1000+int64(t.s.Seq()), c)
	if err := t.s.Check(); err != nil {
		t.Fatalf("after %+v: %v", c, err)
	}
	return r, u
}

func (t *tester) open(id uint64, cash, qty int64) {
	t.Helper()
	if r, _ := t.do(Command{Kind: OpenAccount, Account: id, Cash: cash, Shares: shares(qty)}); r.Reject != Accepted {
		t.Fatal(r)
	}
}

func (t *tester) place(acct uint64, side book.Side, price, qty int64) Result {
	t.Helper()
	t.n++
	c := Command{Kind: PlaceOrder, Account: acct, ClientID: fmt.Sprint("t", t.n), Side: side, Type: book.Limit, Price: price, Qty: qty}
	if price == 0 {
		c.Type = book.Market
	}
	r, _ := t.do(c)
	return r
}

func (t *tester) want(id uint64, cash, stock ledger.Balance) {
	t.Helper()
	a, _, _ := t.s.Account(id)
	if a.Cash != cash || a.Shares[0] != stock {
		t.Fatalf("account %d has %+v %+v, want %+v %+v", id, a.Cash, a.Shares[0], cash, stock)
	}
}

func TestExampleWithMoney(t *testing.T) {
	x := newTester(t)
	x.open(1, 0, 5)
	x.open(2, 0, 10)
	x.open(3, 100000, 0)
	x.place(1, book.Sell, 9800, 5)
	x.place(2, book.Sell, 9900, 10)
	r := x.place(3, book.Buy, 10000, 8)
	if r.Order.Status != Filled || r.Order.Cost != 78700 {
		t.Fatalf("%+v", r.Order)
	}
	x.want(3, ledger.Balance{Free: 100000 - 78700}, ledger.Balance{Free: 8})
	x.want(1, ledger.Balance{Free: 49000}, ledger.Balance{})
	x.want(2, ledger.Balance{Free: 29700}, ledger.Balance{Locked: 7})
}

func TestWaitingOrderLocksAndCancelUnlocks(t *testing.T) {
	x := newTester(t)
	x.open(1, 1000, 10)
	buy := x.place(1, book.Buy, 100, 7)
	sell := x.place(1, book.Sell, 200, 4)
	x.want(1, ledger.Balance{Free: 300, Locked: 700}, ledger.Balance{Free: 6, Locked: 4})
	if r := x.place(1, book.Buy, 100, 4); r.Reject != NoCash {
		t.Fatal("locked cash was spent again", r)
	}
	if r := x.place(1, book.Sell, 300, 7); r.Reject != NoShares {
		t.Fatal("locked shares were sold again", r)
	}
	for _, id := range []uint64{buy.Order.ID, sell.Order.ID} {
		if r, _ := x.do(Command{Kind: CancelOrder, Account: 1, OrderID: id}); r.Reject != Accepted || r.Order.Status != Cancelled {
			t.Fatal(r)
		}
	}
	x.want(1, ledger.Balance{Free: 1000}, ledger.Balance{Free: 10})
	if r, _ := x.do(Command{Kind: CancelOrder, Account: 1, OrderID: buy.Order.ID}); r.Reject != UnknownOrder {
		t.Fatal(r)
	}
}

func TestCannotCancelSomeoneElsesOrder(t *testing.T) {
	x := newTester(t)
	x.open(1, 1000, 0)
	x.open(2, 1000, 0)
	o := x.place(1, book.Buy, 100, 1)
	if r, _ := x.do(Command{Kind: CancelOrder, Account: 2, OrderID: o.Order.ID}); r.Reject != UnknownOrder || r.Order.ID != 0 {
		t.Fatal(r)
	}
	x.want(1, ledger.Balance{Free: 900, Locked: 100}, ledger.Balance{})
}

func TestMarketBuyStopsAtFreeCash(t *testing.T) {
	x := newTester(t)
	x.open(1, 0, 100)
	x.open(2, 1000, 0)
	x.place(2, book.Buy, 10, 50) // locks 500 of the 1000
	x.place(1, book.Sell, 100, 100)
	r := x.place(2, book.Buy, 0, 20)
	if r.Order.Filled != 5 || r.Order.Cancelled != 15 || r.Order.Reason != book.OutOfCash {
		t.Fatalf("%+v", r.Order)
	}
	x.want(2, ledger.Balance{Locked: 500}, ledger.Balance{Free: 5})
}

func TestSelfTradeReleasesTheRest(t *testing.T) {
	x := newTester(t)
	x.open(1, 1000, 10)
	x.place(1, book.Sell, 50, 5)
	r := x.place(1, book.Buy, 60, 5)
	if r.Order.Status != Cancelled || r.Order.Reason != book.SelfTrade {
		t.Fatal(r)
	}
	x.want(1, ledger.Balance{Free: 1000}, ledger.Balance{Free: 5, Locked: 5})
}

func TestRepeatReturnsTheFirstResult(t *testing.T) {
	x := newTester(t)
	x.open(1, 1000, 0)
	x.open(2, 0, 10)
	c := Command{Kind: PlaceOrder, Account: 1, ClientID: "same", Side: book.Buy, Type: book.Limit, Price: 100, Qty: 5}
	first, _ := x.do(c)
	x.place(2, book.Sell, 100, 5) // fills it in between
	again, u := x.do(c)
	if !again.Duplicate || !reflect.DeepEqual(again.Order, first.Order) || len(u.Orders) != 0 {
		t.Fatalf("got %+v, want %+v", again, first)
	}
	x.want(1, ledger.Balance{Free: 500}, ledger.Balance{Free: 5})

	c.Qty = 6
	if r, _ := x.do(c); r.Reject != ClientIDReused {
		t.Fatal(r)
	}
	// The same ID from someone else is a different order.
	c.Account, c.Side = 2, book.Sell
	if r, _ := x.do(c); r.Duplicate {
		t.Fatal(r)
	}
	// A rejection is remembered too.
	big := Command{Kind: PlaceOrder, Account: 1, ClientID: "big", Side: book.Buy, Type: book.Limit, Price: 100, Qty: 100}
	x.do(big)
	if r, _ := x.do(big); !r.Duplicate || r.Reject != NoCash {
		t.Fatal(r)
	}
}

func TestOpenOrdersAreNeverForgotten(t *testing.T) {
	x := newTester(t)
	x.open(1, 1_000_000, 0)
	old := Command{Kind: PlaceOrder, Account: 1, ClientID: "old", Side: book.Buy, Type: book.Limit, Price: 1, Qty: 1}
	x.do(old)
	for range RememberOrders + 100 {
		x.place(1, book.Sell, 5, 1) // rejected, so finished at once
	}
	if n := len(x.s.accounts[1].placed); n != RememberOrders+1 {
		t.Fatalf("%d orders remembered, want %d", n, RememberOrders+1)
	}
	if r, _ := x.do(old); !r.Duplicate {
		t.Fatal("an open order was forgotten")
	}
}

func TestOpenOrderLimit(t *testing.T) {
	x := newTester(t)
	x.open(1, 1_000_000, 0)
	for range MaxOpenOrders {
		x.place(1, book.Buy, 1, 1)
	}
	if r := x.place(1, book.Buy, 1, 1); r.Reject != TooManyOrders {
		t.Fatal(r)
	}
}

// randomCommand makes mostly sensible commands, plus repeats and mistakes.
func randomCommand(rng *rand.Rand, i int, accounts int, previous []Command, waiting []book.Resting) Command {
	acct := uint64(1 + rng.IntN(accounts))
	switch p := rng.IntN(100); {
	case p < 40 && len(waiting) > 0:
		o := waiting[rng.IntN(len(waiting))]
		if p > 2 { // now and then someone tries to cancel an order that is not theirs
			acct = o.Account
		}
		return Command{Kind: CancelOrder, Account: acct, OrderID: o.ID}
	case p < 43 && len(previous) > 0:
		return previous[rng.IntN(len(previous))]
	}
	c := Command{
		Kind: PlaceOrder, Account: acct, ClientID: fmt.Sprint("r", i), Symbol: rng.IntN(len(Symbols)),
		Side: book.Side(1 + rng.IntN(2)), Type: book.Limit, Price: int64(95 + rng.IntN(11)), Qty: int64(1 + rng.IntN(30)),
	}
	if rng.IntN(5) == 0 {
		c.Type, c.Price = book.Market, 0
	}
	return c
}

func TestRulesHoldAfterRandomActions(t *testing.T) {
	for _, seed := range []uint64{1, 2} {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			const accounts, actions = 12, 100_000
			rng := rand.New(rand.NewPCG(seed, 5))
			x := newTester(t)
			for id := uint64(1); id <= accounts; id++ {
				x.open(id, 20_000, 100)
			}
			cash, stock := x.s.ledger.Issued()
			var previous []Command
			seen := map[Status]int{}
			rejects := map[Reject]int{}
			trades := 0
			for i := range actions {
				waiting := x.s.books[rng.IntN(len(Symbols))].Orders(book.Side(1 + rng.IntN(2)))
				c := randomCommand(rng, i, accounts, previous, waiting)
				r, u := x.do(c) // checks rules 1 to 6 on the open orders
				rejects[r.Reject]++
				trades += len(u.Trades)
				for _, o := range u.Orders { // rule 6 for finished orders too
					if o.Filled+o.Waiting()+o.Cancelled != o.Qty {
						t.Fatalf("quantities do not add up: %+v", o)
					}
					seen[o.Status]++
				}
				if c.Kind == PlaceOrder && len(previous) < 5000 {
					previous = append(previous, c)
				}
			}
			endCash, endStock := x.s.ledger.Issued()
			if cash != endCash || !reflect.DeepEqual(stock, endStock) {
				t.Fatal("totals changed")
			}
			for _, r := range []Reject{Accepted, NoCash, NoShares, UnknownOrder} {
				if rejects[r] == 0 {
					t.Errorf("never saw result %q", r)
				}
			}
			if trades < 10_000 || seen[Filled] < 1000 || seen[Cancelled] < 1000 {
				t.Errorf("too little happened: %d trades, %v", trades, seen)
			}
			t.Logf("%d actions, %d trades, orders %v, rejects %v", actions, trades, seen, rejects)
		})
	}
}

func TestCommandEncoding(t *testing.T) {
	for _, c := range []Command{
		{Kind: OpenAccount, Account: 1 << 60, Cash: 5, Shares: []int64{1, 0, 1 << 40}},
		{Kind: PlaceOrder, Account: 7, ClientID: "a-b", Symbol: 2, Side: book.Sell, Type: book.Limit, Price: MaxPrice, Qty: MaxQty},
		{Kind: CancelOrder, Account: 7, OrderID: 1 << 50},
	} {
		b := c.encode(1234567)
		got, ts, err := decode(b)
		if err != nil || ts != 1234567 || !reflect.DeepEqual(got, c) {
			t.Fatalf("got %+v %d %v, want %+v", got, ts, err, c)
		}
		for n := range b {
			if _, _, err := decode(b[:n]); err == nil {
				t.Fatalf("decoding only %d of %d bytes should fail", n, len(b))
			}
		}
		if _, _, err := decode(append(b, 0)); err == nil {
			t.Fatal("extra bytes should fail")
		}
	}
}
