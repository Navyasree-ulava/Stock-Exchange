// Package engine owns the whole exchange: every book, balance and order.
//
// State is plain, single-threaded and deterministic. Engine wraps it in one
// goroutine that logs each command to disk before applying it.
package engine

import (
	"fmt"
	"sort"

	"stockexchange/internal/book"
	"stockexchange/internal/ledger"
)

// Status is where an order is in its life.
type Status uint8

const (
	Open Status = iota + 1
	Filled
	Cancelled
	Rejected
)

func (s Status) String() string {
	return [...]string{"", "open", "filled", "cancelled", "rejected"}[s]
}

// Reject says why a command was refused.
type Reject uint8

const (
	Accepted Reject = iota
	NoAccount
	NoCash
	NoShares
	TooManyOrders
	UnknownOrder
	ClientIDReused
	BadCommand
)

func (r Reject) String() string {
	return [...]string{"", "no_account", "not_enough_cash", "not_enough_shares", "too_many_open_orders",
		"order_not_open", "client_id_reused", "bad_command"}[r]
}

// Order is an order and everything that has happened to it.
// While it is open, Qty - Filled - Cancelled is the quantity still waiting.
type Order struct {
	ID        uint64
	Account   uint64
	ClientID  string
	Symbol    int
	Side      book.Side
	Type      book.Type
	Price     int64
	Qty       int64
	Filled    int64
	Cancelled int64
	Cost      int64 // total paise traded so far
	Status    Status
	Reason    book.CancelReason
	Reject    Reject
	CreatedAt int64
	UpdatedAt int64
}

// Waiting is the quantity still in the book.
func (o Order) Waiting() int64 {
	if o.Status != Open {
		return 0
	}
	return o.Qty - o.Filled - o.Cancelled
}

// Trade is one match between a buyer and a seller.
type Trade struct {
	ID        uint64
	Symbol    int
	Price     int64
	Qty       int64
	TakerSide book.Side // the side that arrived second
	BuyOrder  uint64
	SellOrder uint64
	Buyer     uint64
	Seller    uint64
	Time      int64
}

// LevelChange is the new total quantity at one price. Zero means it is empty.
type LevelChange struct {
	Symbol int
	Side   book.Side
	Price  int64
	Qty    int64
}

// Update is everything one command changed.
type Update struct {
	Seq      uint64
	Time     int64
	Trades   []Trade
	Levels   []LevelChange
	Orders   []Order          // new state of every order touched
	Accounts []ledger.Account // new balances of every account touched
}

// Result is the answer to one command.
type Result struct {
	Reject    Reject
	Duplicate bool  // this client order ID or account was already handled
	Order     Order // for PlaceOrder and CancelOrder
}

type account struct {
	open map[uint64]*Order
	// placed holds the first answer given for each client order ID. An entry
	// stays at least as long as its order is open. After that the oldest are
	// forgotten once there are more than RememberOrders.
	placed   map[string]Order
	finished []string
}

// State is the whole exchange. The same commands always produce the same
// state. It must only be used by one goroutine at a time.
type State struct {
	seq       uint64
	time      int64
	nextOrder uint64
	nextTrade uint64
	books     []*book.Book
	last      []int64 // last trade price per symbol
	ledger    *ledger.Ledger
	accounts  map[uint64]*account
	orders    map[uint64]*Order // open orders only
}

// NewState returns an exchange with no accounts.
func NewState() *State {
	s := &State{
		nextOrder: 1, nextTrade: 1,
		last:     make([]int64, len(Symbols)),
		ledger:   ledger.New(len(Symbols)),
		accounts: map[uint64]*account{},
		orders:   map[uint64]*Order{},
	}
	for range Symbols {
		s.books = append(s.books, book.New())
	}
	return s
}

func (s *State) addAccount(id uint64) *account {
	a := &account{open: map[uint64]*Order{}, placed: map[string]Order{}}
	s.accounts[id] = a
	return a
}

// must stops the program. It guards steps that were already checked, so a
// failure means a bug, and carrying on could corrupt balances.
func must(err error) {
	if err != nil {
		panic(fmt.Sprintf("engine bug: %v", err))
	}
}

// Apply runs one command. seq must be exactly one more than the last.
func (s *State) Apply(seq uint64, ts int64, c Command) (Result, Update) {
	if seq != s.seq+1 {
		panic(fmt.Sprintf("engine bug: command %d applied after %d", seq, s.seq))
	}
	s.seq, s.time = seq, ts
	u := Update{Seq: seq, Time: ts}
	if c.Validate() != nil {
		return Result{Reject: BadCommand}, u
	}
	var r Result
	switch c.Kind {
	case OpenAccount:
		r = s.open(c, &u)
	case PlaceOrder:
		r = s.place(c, &u)
	case CancelOrder:
		r = s.cancel(c, &u)
	}
	return r, u
}

func (s *State) open(c Command, u *Update) Result {
	if _, ok := s.accounts[c.Account]; ok {
		return Result{Duplicate: true}
	}
	if err := s.ledger.Open(c.Account, c.Cash, c.Shares); err != nil {
		return Result{Reject: BadCommand}
	}
	s.addAccount(c.Account)
	s.touchAccounts(u, c.Account)
	return Result{}
}

func sameOrder(o Order, c Command) bool {
	return o.Symbol == c.Symbol && o.Side == c.Side && o.Type == c.Type && o.Price == c.Price && o.Qty == c.Qty
}

func (s *State) place(c Command, u *Update) Result {
	acct, ok := s.accounts[c.Account]
	if !ok {
		return Result{Reject: NoAccount}
	}
	if first, ok := acct.placed[c.ClientID]; ok {
		if !sameOrder(first, c) {
			return Result{Reject: ClientIDReused, Duplicate: true}
		}
		return Result{Reject: first.Reject, Duplicate: true, Order: first}
	}

	o := &Order{
		ID: s.nextOrder, Account: c.Account, ClientID: c.ClientID, Symbol: c.Symbol, Side: c.Side,
		Type: c.Type, Price: c.Price, Qty: c.Qty, CreatedAt: s.time, UpdatedAt: s.time,
	}
	s.nextOrder++

	budget, reject := s.reserve(acct, c)
	if reject != Accepted {
		o.Status, o.Reject, o.Cancelled = Rejected, reject, o.Qty
		s.remember(acct, o)
		u.Orders = append(u.Orders, *o)
		return Result{Reject: reject, Order: *o}
	}

	bk := s.books[c.Symbol]
	res := bk.Submit(book.Incoming{
		ID: o.ID, Account: o.Account, Side: o.Side, Type: o.Type, Price: o.Price, Qty: o.Qty, Budget: budget,
	})
	touched := make([]uint64, 0, len(res.Fills)+1)
	touched = append(touched, o.Account)
	for _, f := range res.Fills {
		s.fill(o, f, u)
		touched = append(touched, f.MakerAccount)
	}

	switch {
	case res.Resting > 0:
		o.Status = Open
		s.orders[o.ID] = o
		acct.open[o.ID] = o
		u.Levels = append(u.Levels, LevelChange{o.Symbol, o.Side, o.Price, bk.QtyAt(o.Side, o.Price)})
	case res.Cancelled > 0:
		o.Status, o.Reason, o.Cancelled = Cancelled, res.Reason, res.Cancelled
		s.release(o, res.Cancelled)
	default:
		o.Status = Filled
	}
	s.remember(acct, o)
	u.Orders = append(u.Orders, *o)
	s.touchAccounts(u, touched...)
	return Result{Order: *o}
}

// reserve locks what the order could need. A market buy has no price limit,
// so instead of a lock it gets a budget: all of the buyer's free cash.
func (s *State) reserve(acct *account, c Command) (budget int64, r Reject) {
	if c.Type == book.Limit && len(acct.open) >= MaxOpenOrders {
		return 0, TooManyOrders
	}
	if c.Side == book.Sell {
		if s.ledger.LockShares(c.Account, c.Symbol, c.Qty) != nil {
			return 0, NoShares
		}
		return 0, Accepted
	}
	if c.Type == book.Market {
		if budget = s.ledger.FreeCash(c.Account); budget == 0 {
			return 0, NoCash
		}
		return budget, Accepted
	}
	cost, err := ledger.Mul(c.Price, c.Qty)
	if err != nil || s.ledger.LockCash(c.Account, cost) != nil {
		return 0, NoCash
	}
	return 0, Accepted
}

// release gives back what was reserved for a quantity that will not trade.
func (s *State) release(o *Order, qty int64) {
	if o.Side == book.Sell {
		must(s.ledger.UnlockShares(o.Account, o.Symbol, qty))
	} else if o.Type == book.Limit {
		must(s.ledger.UnlockCash(o.Account, o.Price*qty))
	}
}

func (s *State) fill(taker *Order, f book.Fill, u *Update) {
	maker := s.orders[f.MakerID]
	buy, sell := taker, maker
	if taker.Side == book.Sell {
		buy, sell = maker, taker
	}
	must(s.ledger.Settle(ledger.Trade{
		Buyer: buy.Account, Seller: sell.Account, Symbol: taker.Symbol,
		Qty: f.Qty, Price: f.Price, LockedPrice: buy.Price,
	}))
	for _, o := range []*Order{taker, maker} {
		o.Filled += f.Qty
		o.Cost += f.Price * f.Qty
		o.UpdatedAt = s.time
	}
	if maker.Filled+maker.Cancelled == maker.Qty {
		maker.Status = Filled
		s.finish(maker)
	}
	s.last[taker.Symbol] = f.Price
	u.Trades = append(u.Trades, Trade{
		ID: s.nextTrade, Symbol: taker.Symbol, Price: f.Price, Qty: f.Qty, TakerSide: taker.Side,
		BuyOrder: buy.ID, SellOrder: sell.ID, Buyer: buy.Account, Seller: sell.Account, Time: s.time,
	})
	s.nextTrade++
	u.Orders = append(u.Orders, *maker)
	// Fills arrive in price order, so a repeated price is always the last one.
	change := LevelChange{maker.Symbol, maker.Side, f.Price, s.books[maker.Symbol].QtyAt(maker.Side, f.Price)}
	if n := len(u.Levels); n > 0 && u.Levels[n-1].Price == f.Price {
		u.Levels[n-1] = change
	} else {
		u.Levels = append(u.Levels, change)
	}
}

func (s *State) cancel(c Command, u *Update) Result {
	o, ok := s.orders[c.OrderID]
	// Someone else's order looks exactly like one that does not exist.
	if !ok || o.Account != c.Account {
		return Result{Reject: UnknownOrder}
	}
	rest, ok := s.books[o.Symbol].Cancel(o.ID)
	if !ok {
		panic("engine bug: open order is missing from the book")
	}
	s.release(o, rest.Qty)
	o.Cancelled += rest.Qty
	o.Status, o.Reason, o.UpdatedAt = Cancelled, book.UserCancelled, s.time
	s.finish(o)
	u.Orders = append(u.Orders, *o)
	u.Levels = append(u.Levels, LevelChange{o.Symbol, o.Side, o.Price, s.books[o.Symbol].QtyAt(o.Side, o.Price)})
	s.touchAccounts(u, o.Account)
	return Result{Order: *o}
}

// remember stores the first answer for a client order ID.
func (s *State) remember(a *account, o *Order) {
	a.placed[o.ClientID] = *o
	if o.Status != Open {
		a.forgetOldest(o.ClientID)
	}
}

// finish is called when a waiting order is filled or cancelled.
func (s *State) finish(o *Order) {
	a := s.accounts[o.Account]
	delete(s.orders, o.ID)
	delete(a.open, o.ID)
	a.forgetOldest(o.ClientID)
}

func (a *account) forgetOldest(added string) {
	a.finished = append(a.finished, added)
	if len(a.finished) > RememberOrders {
		delete(a.placed, a.finished[0])
		a.finished[0] = ""
		a.finished = a.finished[1:]
	}
}

func (s *State) touchAccounts(u *Update, ids ...uint64) {
next:
	for i, id := range ids {
		for _, earlier := range ids[:i] {
			if earlier == id {
				continue next
			}
		}
		if a, ok := s.ledger.Get(id); ok {
			u.Accounts = append(u.Accounts, a)
		}
	}
}

// Seq is the number of the last command applied.
func (s *State) Seq() uint64 { return s.seq }

// Time is the timestamp of the last command applied.
func (s *State) Time() int64 { return s.time }

// Accounts is the number of accounts.
func (s *State) Accounts() int { return len(s.accounts) }

// LastPrice is the last trade price of a symbol, or 0 before any trade.
func (s *State) LastPrice(symbol int) int64 { return s.last[symbol] }

// Best returns the best price on one side of a book.
func (s *State) Best(symbol int, side book.Side) (int64, bool) { return s.books[symbol].Best(side) }

// Depth lists one side of a book, best price first. A limit of 0 means all.
func (s *State) Depth(symbol int, side book.Side, limit int) []book.Level {
	return s.books[symbol].Depth(side, limit)
}

// Account returns an account's balances and its open orders, oldest first.
func (s *State) Account(id uint64) (ledger.Account, []Order, bool) {
	l, ok := s.ledger.Get(id)
	if !ok {
		return ledger.Account{}, nil, false
	}
	return l, sortedOrders(s.accounts[id].open), true
}

func sortedOrders(m map[uint64]*Order) []Order {
	out := make([]Order, 0, len(m))
	for _, o := range m {
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Check verifies the rules that must always be true. It reads everything, so
// it is for tests, recovery and occasional health checks.
func (s *State) Check() error {
	// Rules 1, 2 and 3: totals never change and nothing is negative.
	if err := s.ledger.Check(); err != nil {
		return err
	}
	// Rule 4: the best bid is below the best ask.
	waiting := 0
	for i, b := range s.books {
		bid, okBid := b.Best(book.Buy)
		ask, okAsk := b.Best(book.Sell)
		if okBid && okAsk && bid >= ask {
			return fmt.Errorf("%s book is crossed: bid %d, ask %d", Symbols[i].Name, bid, ask)
		}
		waiting += b.Len()
	}
	if waiting != len(s.orders) {
		return fmt.Errorf("books hold %d orders, but %d are open", waiting, len(s.orders))
	}
	// Rules 5 and 6: locks match waiting orders, and quantities add up.
	type locks struct {
		cash   int64
		shares []int64
	}
	want := map[uint64]*locks{}
	for id := range s.accounts {
		want[id] = &locks{shares: make([]int64, len(Symbols))}
	}
	for id, o := range s.orders {
		r, ok := s.books[o.Symbol].Get(id)
		if !ok {
			return fmt.Errorf("open order %d is not in its book", id)
		}
		if o.Filled+r.Qty+o.Cancelled != o.Qty || o.Waiting() != r.Qty {
			return fmt.Errorf("order %d quantities do not add up: %+v, waiting %d", id, *o, r.Qty)
		}
		if s.accounts[o.Account].open[id] != o {
			return fmt.Errorf("order %d is missing from account %d", id, o.Account)
		}
		if o.Side == book.Buy {
			want[o.Account].cash += o.Price * r.Qty
		} else {
			want[o.Account].shares[o.Symbol] += r.Qty
		}
	}
	for id, w := range want {
		a, ok := s.ledger.Get(id)
		if !ok {
			return fmt.Errorf("account %d is not in the ledger", id)
		}
		if a.Cash.Locked != w.cash {
			return fmt.Errorf("account %d has %d cash locked, but its orders need %d", id, a.Cash.Locked, w.cash)
		}
		for i := range Symbols {
			if a.Shares[i].Locked != w.shares[i] {
				return fmt.Errorf("account %d has %d %s locked, but its orders need %d", id, a.Shares[i].Locked, Symbols[i].Name, w.shares[i])
			}
		}
	}
	return nil
}
