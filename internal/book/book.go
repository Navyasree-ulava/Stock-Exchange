// Package book is the order book for one symbol and the matching rules.
//
// It knows nothing about money, networks, disks or clocks. The same calls in
// the same order always give the same result.
package book

import "sort"

// Side says whether an order buys or sells.
type Side uint8

const (
	Buy  Side = 1
	Sell Side = 2
)

// Opposite returns the side an order trades against.
func (s Side) Opposite() Side {
	if s == Buy {
		return Sell
	}
	return Buy
}

func (s Side) String() string {
	switch s {
	case Buy:
		return "buy"
	case Sell:
		return "sell"
	}
	return "unknown"
}

// Type is the kind of order.
type Type uint8

const (
	Limit  Type = 1
	Market Type = 2
)

func (t Type) String() string {
	switch t {
	case Limit:
		return "limit"
	case Market:
		return "market"
	}
	return "unknown"
}

// CancelReason says why part of a new order did not trade or wait.
type CancelReason uint8

const (
	NotCancelled  CancelReason = iota
	NoLiquidity                // market order ran out of orders to match
	OutOfCash                  // market buy ran out of the buyer's cash
	SelfTrade                  // the next match would have been the same account
	UserCancelled              // set by the engine when a user cancels
)

func (r CancelReason) String() string {
	switch r {
	case NoLiquidity:
		return "no_liquidity"
	case OutOfCash:
		return "out_of_cash"
	case SelfTrade:
		return "self_trade"
	case UserCancelled:
		return "user_cancelled"
	}
	return ""
}

// Incoming is a new order arriving at the book. The caller must already have
// checked that Qty is positive and, for limit orders, that Price is positive.
type Incoming struct {
	ID      uint64
	Account uint64
	Side    Side
	Type    Type
	Price   int64 // paise, limit orders only
	Qty     int64
	Budget  int64 // paise, market buys only: the most this order may spend
}

// Fill is one match against an order that was already waiting.
type Fill struct {
	MakerID      uint64
	MakerAccount uint64
	Price        int64 // always the waiting order's price
	Qty          int64
}

// Result says what happened to a new order.
// Filled + Resting + Cancelled always equals the original quantity.
type Result struct {
	Fills     []Fill
	Filled    int64
	Resting   int64
	Cancelled int64
	Reason    CancelReason
}

// Resting is an order waiting in the book.
type Resting struct {
	ID      uint64
	Account uint64
	Side    Side
	Price   int64
	Qty     int64 // quantity still waiting
}

// Level is the total quantity waiting at one price.
type Level struct {
	Price  int64
	Qty    int64
	Orders int
}

// node is a waiting order inside its price level's linked list.
type node struct {
	Resting
	level      *level
	prev, next *node
}

// level is a first-come, first-served list of orders at one price.
type level struct {
	price      int64
	qty        int64
	count      int
	head, tail *node
}

func (l *level) push(n *node) {
	n.level = l
	n.prev = l.tail
	if l.tail != nil {
		l.tail.next = n
	} else {
		l.head = n
	}
	l.tail = n
	l.qty += n.Qty
	l.count++
}

func (l *level) unlink(n *node) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		l.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		l.tail = n.prev
	}
	l.qty -= n.Qty
	l.count--
	n.prev, n.next, n.level = nil, nil, nil
}

// Book holds every waiting order for one symbol.
//
// Each side is a slice of price levels sorted from worst to best, so the best
// price is the last element. Reading it is O(1), and removing it is O(1)
// because nothing has to shift. Finding another price is a binary search.
type Book struct {
	bids   []*level // prices ascending, best (highest) last
	asks   []*level // prices descending, best (lowest) last
	orders map[uint64]*node
}

// New returns an empty book.
func New() *Book {
	return &Book{orders: make(map[uint64]*node)}
}

func (b *Book) side(s Side) *[]*level {
	if s == Buy {
		return &b.bids
	}
	return &b.asks
}

// search returns where price is, or where it should be inserted.
func search(levels []*level, s Side, price int64) (int, bool) {
	i := sort.Search(len(levels), func(i int) bool {
		if s == Buy {
			return levels[i].price >= price
		}
		return levels[i].price <= price
	})
	return i, i < len(levels) && levels[i].price == price
}

// Submit matches a new order and, for limit orders, leaves the rest waiting.
func (b *Book) Submit(in Incoming) Result {
	var res Result
	remaining := in.Qty
	budget := in.Budget
	opposite := b.side(in.Side.Opposite())

match:
	for remaining > 0 {
		if len(*opposite) == 0 {
			break
		}
		best := (*opposite)[len(*opposite)-1]
		if in.Type == Limit && !crosses(in.Side, in.Price, best.price) {
			break
		}
		maker := best.head
		if maker.Account == in.Account {
			res.Reason = SelfTrade
			break
		}
		qty := min(remaining, maker.Qty)
		if in.Type == Market && in.Side == Buy {
			affordable := budget / best.price
			if affordable < qty {
				qty = affordable
				res.Reason = OutOfCash
			}
			if qty == 0 {
				break match
			}
			budget -= qty * best.price
		}
		res.Fills = append(res.Fills, Fill{
			MakerID: maker.ID, MakerAccount: maker.Account, Price: best.price, Qty: qty,
		})
		remaining -= qty
		res.Filled += qty
		if qty == maker.Qty {
			b.remove(maker)
		} else {
			maker.Qty -= qty
			best.qty -= qty
		}
		if res.Reason == OutOfCash {
			break
		}
	}

	if remaining == 0 {
		return res
	}
	if in.Type == Limit && res.Reason == NotCancelled {
		b.Rest(Resting{ID: in.ID, Account: in.Account, Side: in.Side, Price: in.Price, Qty: remaining})
		res.Resting = remaining
		return res
	}
	if res.Reason == NotCancelled {
		res.Reason = NoLiquidity
	}
	res.Cancelled = remaining
	return res
}

// crosses reports whether a limit price is good enough to trade at best.
func crosses(s Side, limit, best int64) bool {
	if s == Buy {
		return best <= limit
	}
	return best >= limit
}

// Rest puts an order at the back of the queue at its price without matching.
// Submit uses it, and so does recovery when it rebuilds a book.
func (b *Book) Rest(o Resting) {
	levels := b.side(o.Side)
	i, found := search(*levels, o.Side, o.Price)
	if !found {
		*levels = append(*levels, nil)
		copy((*levels)[i+1:], (*levels)[i:])
		(*levels)[i] = &level{price: o.Price}
	}
	n := &node{Resting: o}
	(*levels)[i].push(n)
	b.orders[o.ID] = n
}

// Cancel removes a waiting order and returns it as it was.
func (b *Book) Cancel(id uint64) (Resting, bool) {
	n, ok := b.orders[id]
	if !ok {
		return Resting{}, false
	}
	o := n.Resting
	b.remove(n)
	return o, true
}

func (b *Book) remove(n *node) {
	l := n.level
	delete(b.orders, n.ID)
	l.unlink(n)
	if l.count > 0 {
		return
	}
	levels := b.side(n.Side)
	i := len(*levels) - 1
	if (*levels)[i] != l {
		i, _ = search(*levels, n.Side, l.price)
	}
	copy((*levels)[i:], (*levels)[i+1:])
	(*levels)[len(*levels)-1] = nil
	*levels = (*levels)[:len(*levels)-1]
}

// Best returns the best price on a side.
func (b *Book) Best(s Side) (price int64, ok bool) {
	levels := *b.side(s)
	if len(levels) == 0 {
		return 0, false
	}
	return levels[len(levels)-1].price, true
}

// QtyAt returns the total quantity waiting at a price, or zero.
func (b *Book) QtyAt(s Side, price int64) int64 {
	levels := *b.side(s)
	if i, ok := search(levels, s, price); ok {
		return levels[i].qty
	}
	return 0
}

// Depth lists price levels from best to worst. A limit of 0 means all.
func (b *Book) Depth(s Side, limit int) []Level {
	levels := *b.side(s)
	n := len(levels)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]Level, 0, n)
	for i := 0; i < n; i++ {
		l := levels[len(levels)-1-i]
		out = append(out, Level{Price: l.price, Qty: l.qty, Orders: l.count})
	}
	return out
}

// Orders lists waiting orders on a side in the order they would trade.
func (b *Book) Orders(s Side) []Resting {
	var out []Resting
	levels := *b.side(s)
	for i := len(levels) - 1; i >= 0; i-- {
		for n := levels[i].head; n != nil; n = n.next {
			out = append(out, n.Resting)
		}
	}
	return out
}

// Get returns a waiting order.
func (b *Book) Get(id uint64) (Resting, bool) {
	if n, ok := b.orders[id]; ok {
		return n.Resting, true
	}
	return Resting{}, false
}

// Len is the number of waiting orders.
func (b *Book) Len() int { return len(b.orders) }
