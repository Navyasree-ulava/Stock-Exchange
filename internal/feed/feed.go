// Package feed sends live changes to WebSocket viewers.
//
// One goroutine, the hub, keeps its own copy of every book's price levels.
// Changes are gathered and sent about 20 times a second, so a burst of
// orders becomes one message. Each symbol's messages are numbered. A viewer
// first gets the full book with number n, then changes n+1, n+2 and so on.
//
// Nothing here can slow the engine: Publish never waits, and a viewer that
// cannot keep up is disconnected.
package feed

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"sync/atomic"
	"time"

	"stockexchange/internal/book"
	"stockexchange/internal/engine"
	"stockexchange/internal/wire"
)

const (
	flushEvery   = 50 * time.Millisecond
	sendBuffer   = 256 // messages one viewer may fall behind by
	maxTradesMsg = 200 // trades per message, newest are kept
)

// Reader lets the hub look at the engine's state.
type Reader interface {
	Read(ctx context.Context, fn func(*engine.State)) error
}

// Client is one connected viewer.
type Client struct {
	Account uint64 // 0 when not logged in
	Session string // so that logging out can close the connection
	Send    chan []byte
	Close   func(reason string) // must not wait
	symbol  int
	gone    bool
}

// NewClient makes a viewer that has not subscribed to anything yet.
func NewClient(account uint64, session string, close func(string)) *Client {
	return &Client{Account: account, Session: session, Send: make(chan []byte, sendBuffer), Close: close, symbol: -1}
}

type symbolState struct {
	seq    uint64
	levels [3]map[int64]int64 // by side: price to quantity
	dirty  [3]map[int64]bool
	trades []wire.Trade
	last   int64
}

// Hub owns all viewers.
type Hub struct {
	engine  Reader
	log     *slog.Logger
	updates chan []engine.Update
	missed  atomic.Bool
	calls   chan func()
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	count   atomic.Int64

	// Only the hub goroutine touches what follows.
	seq      uint64
	stale    bool
	symbols  []*symbolState
	clients  map[*Client]bool
	accounts map[uint64]map[*Client]bool
	orders   map[uint64][]engine.Order // private changes since the last flush
	balances map[uint64]wire.Account
	tickers  bool
}

// NewHub makes a hub. Call Run once the engine is running.
func NewHub(log *slog.Logger) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	h := &Hub{
		log: log, updates: make(chan []engine.Update, 1024), calls: make(chan func(), 64),
		ctx: ctx, cancel: cancel, done: make(chan struct{}), stale: true,
		clients: map[*Client]bool{}, accounts: map[uint64]map[*Client]bool{},
		orders: map[uint64][]engine.Order{}, balances: map[uint64]wire.Account{},
	}
	for range engine.Symbols {
		h.symbols = append(h.symbols, newSymbolState())
	}
	return h
}

func newSymbolState() *symbolState {
	s := &symbolState{}
	s.clear()
	return s
}

func (s *symbolState) clear() {
	for i := range s.levels {
		s.levels[i], s.dirty[i] = map[int64]int64{}, map[int64]bool{}
	}
}

// Publish hands over changes. If the hub is too far behind they are dropped,
// and the hub reads the full books from the engine later instead.
func (h *Hub) Publish(u []engine.Update) {
	select {
	case h.updates <- u:
	default:
		h.missed.Store(true)
	}
}

// Run works until Stop.
func (h *Hub) Run(r Reader) {
	h.engine = r
	defer close(h.done)
	tick := time.NewTicker(flushEvery)
	defer tick.Stop()
	h.reload()
	for {
		select {
		case <-h.ctx.Done():
			for c := range h.clients {
				h.drop(c, "server is restarting")
			}
			return
		case batch := <-h.updates:
			for _, u := range batch {
				h.apply(u)
			}
		case fn := <-h.calls:
			fn()
		case <-tick.C:
			if h.missed.Swap(false) {
				h.stale = true
			}
			if h.stale {
				h.reload()
			}
			h.flush()
		}
	}
}

// Stop disconnects everyone.
func (h *Hub) Stop() {
	h.cancel()
	<-h.done
}

// Viewers is the number of connected viewers.
func (h *Hub) Viewers() int { return int(h.count.Load()) }

func (h *Hub) apply(u engine.Update) {
	if h.stale || u.Seq <= h.seq {
		return // reload covers these
	}
	if u.Seq != h.seq+1 {
		h.stale = true
		return
	}
	h.seq = u.Seq
	for _, l := range u.Levels {
		s := h.symbols[l.Symbol]
		if l.Qty == 0 {
			delete(s.levels[l.Side], l.Price)
		} else {
			s.levels[l.Side][l.Price] = l.Qty
		}
		s.dirty[l.Side][l.Price] = true
		h.tickers = true
	}
	for _, t := range u.Trades {
		s := h.symbols[t.Symbol]
		s.last = t.Price
		s.trades = append(s.trades, wire.FromTrade(t))
		if len(s.trades) > 2*maxTradesMsg {
			s.trades = append(s.trades[:0], s.trades[len(s.trades)-maxTradesMsg:]...)
		}
	}
	for _, o := range u.Orders {
		if len(h.accounts[o.Account]) > 0 {
			h.orders[o.Account] = append(h.orders[o.Account], o)
		}
	}
	for _, a := range u.Accounts {
		if len(h.accounts[a.ID]) > 0 {
			h.balances[a.ID] = wire.FromAccount(a)
		}
	}
}

// reload copies every book from the engine and starts all viewers afresh.
func (h *Hub) reload() {
	fresh := make([]*symbolState, len(h.symbols))
	var seq uint64
	ctx, cancel := context.WithTimeout(h.ctx, time.Second)
	defer cancel()
	copied := make(chan struct{})
	err := h.engine.Read(ctx, func(s *engine.State) {
		defer close(copied)
		seq = s.Seq()
		for i := range fresh {
			f := newSymbolState()
			f.last = s.LastPrice(i)
			for _, side := range []book.Side{book.Buy, book.Sell} {
				for _, l := range s.Depth(i, side, 0) {
					f.levels[side][l.Price] = l.Qty
				}
			}
			fresh[i] = f
		}
	})
	if err != nil {
		h.stale = true // try again on the next tick
		// The read may still be running after a timeout, but it only touches
		// fresh and seq, which are not used after this point.
		return
	}
	<-copied
	for i, f := range fresh {
		f.seq = h.symbols[i].seq + 1
		h.symbols[i] = f
	}
	h.seq, h.stale, h.tickers = seq, false, true
	clear(h.orders)
	clear(h.balances)
	refresh := encode(map[string]string{"type": "refresh"})
	for c := range h.clients {
		if c.symbol >= 0 {
			h.send(c, h.fullBook(c.symbol))
		}
		h.send(c, refresh)
	}
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain structs are encoded here
	}
	return b
}

type bookMsg struct {
	Type   string       `json:"type"` // "book" is everything, "delta" is changes
	Symbol string       `json:"symbol"`
	Seq    uint64       `json:"seq"`
	Bids   []wire.Level `json:"bids"`
	Asks   []wire.Level `json:"asks"`
}

func (h *Hub) fullBook(symbol int) []byte {
	s := h.symbols[symbol]
	m := bookMsg{Type: "book", Symbol: engine.Symbols[symbol].Name, Seq: s.seq, Bids: []wire.Level{}, Asks: []wire.Level{}}
	for p, q := range s.levels[book.Buy] {
		m.Bids = append(m.Bids, wire.Level{p, q})
	}
	for p, q := range s.levels[book.Sell] {
		m.Asks = append(m.Asks, wire.Level{p, q})
	}
	sort.Slice(m.Bids, func(i, j int) bool { return m.Bids[i][0] > m.Bids[j][0] })
	sort.Slice(m.Asks, func(i, j int) bool { return m.Asks[i][0] < m.Asks[j][0] })
	return encode(m)
}

// Ticker is a symbol's headline prices. Zero means there is none yet.
type Ticker struct {
	Symbol string `json:"symbol"`
	Last   int64  `json:"last"`
	Bid    int64  `json:"bid"`
	Ask    int64  `json:"ask"`
}

func (h *Hub) tickerMsg() []byte {
	list := make([]Ticker, len(h.symbols))
	for i, s := range h.symbols {
		t := Ticker{Symbol: engine.Symbols[i].Name, Last: s.last}
		for p := range s.levels[book.Buy] {
			t.Bid = max(t.Bid, p)
		}
		for p := range s.levels[book.Sell] {
			if t.Ask == 0 || p < t.Ask {
				t.Ask = p
			}
		}
		list[i] = t
	}
	return encode(map[string]any{"type": "tickers", "tickers": list})
}

func (h *Hub) flush() {
	if h.stale {
		return
	}
	for i, s := range h.symbols {
		if len(s.dirty[book.Buy])+len(s.dirty[book.Sell]) > 0 {
			s.seq++
			m := bookMsg{Type: "delta", Symbol: engine.Symbols[i].Name, Seq: s.seq, Bids: s.changes(book.Buy), Asks: s.changes(book.Sell)}
			h.toSymbol(i, m)
		}
		if len(s.trades) > 0 {
			list := s.trades[max(0, len(s.trades)-maxTradesMsg):]
			h.toSymbol(i, map[string]any{"type": "trades", "symbol": engine.Symbols[i].Name, "trades": list})
			s.trades = s.trades[:0]
		}
	}
	if h.tickers {
		h.tickers = false
		if len(h.clients) > 0 {
			b := h.tickerMsg()
			for c := range h.clients {
				h.send(c, b)
			}
		}
	}
	// Private changes go only to the connections of that account.
	for id, orders := range h.orders {
		latest := map[uint64]int{}
		list := []wire.Order{}
		for _, o := range orders {
			if i, ok := latest[o.ID]; ok {
				list[i] = wire.FromOrder(o)
				continue
			}
			latest[o.ID] = len(list)
			list = append(list, wire.FromOrder(o))
		}
		h.toAccount(id, map[string]any{"type": "orders", "orders": list})
	}
	for id, a := range h.balances {
		h.toAccount(id, map[string]any{"type": "account", "seq": h.seq, "account": a})
	}
	clear(h.orders)
	clear(h.balances)
}

func (s *symbolState) changes(side book.Side) []wire.Level {
	out := make([]wire.Level, 0, len(s.dirty[side]))
	for p := range s.dirty[side] {
		out = append(out, wire.Level{p, s.levels[side][p]})
	}
	clear(s.dirty[side])
	return out
}

func (h *Hub) toSymbol(symbol int, msg any) {
	var b []byte
	for c := range h.clients {
		if c.symbol == symbol {
			if b == nil {
				b = encode(msg)
			}
			h.send(c, b)
		}
	}
}

func (h *Hub) toAccount(id uint64, msg any) {
	b := encode(msg)
	for c := range h.accounts[id] {
		h.send(c, b)
	}
}

func (h *Hub) send(c *Client, b []byte) {
	if c.gone {
		return
	}
	select {
	case c.Send <- b:
	default:
		h.log.Info("disconnecting a viewer that cannot keep up")
		h.drop(c, "too slow")
	}
}

func (h *Hub) drop(c *Client, reason string) {
	if c.gone {
		return
	}
	c.gone = true
	delete(h.clients, c)
	h.count.Store(int64(len(h.clients)))
	if m := h.accounts[c.Account]; m != nil {
		delete(m, c)
		if len(m) == 0 {
			delete(h.accounts, c.Account)
		}
	}
	c.Close(reason)
}

// call runs fn on the hub goroutine.
func (h *Hub) call(fn func()) {
	select {
	case h.calls <- fn:
	case <-h.ctx.Done():
	}
}

// Add connects a viewer.
func (h *Hub) Add(c *Client) {
	h.call(func() {
		h.clients[c] = true
		h.count.Store(int64(len(h.clients)))
		if c.Account != 0 {
			if h.accounts[c.Account] == nil {
				h.accounts[c.Account] = map[*Client]bool{}
			}
			h.accounts[c.Account][c] = true
		}
		if !h.stale {
			h.send(c, h.tickerMsg())
		}
	})
}

// Remove disconnects a viewer.
func (h *Hub) Remove(c *Client) { h.call(func() { h.drop(c, "bye") }) }

// Subscribe sends the full book of a symbol, then its changes. Subscribing
// again is how a viewer that missed a message gets a new full book.
func (h *Hub) Subscribe(c *Client, symbol int) {
	h.call(func() {
		if c.gone {
			return
		}
		c.symbol = symbol
		if !h.stale { // otherwise reload will send it
			h.send(c, h.fullBook(symbol))
		}
	})
}

// EndSession disconnects every viewer that used a login session.
func (h *Hub) EndSession(session string) {
	h.call(func() {
		for c := range h.clients {
			if c.Session == session {
				h.drop(c, "logged out")
			}
		}
	})
}
