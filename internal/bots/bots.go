// Package bots has simulated traders that keep the market moving.
//
// They use ordinary accounts and send the same commands as everyone else, so
// all rules and limits on money apply to them too.
package bots

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"stockexchange/internal/book"
	"stockexchange/internal/engine"
)

// Exchange is what a robot can do, which is the same as any user.
type Exchange interface {
	Submit(ctx context.Context, c engine.Command) (engine.Result, error)
	Read(ctx context.Context, fn func(*engine.State)) error
}

const (
	randomTraders = 4
	makerLevels   = 8
	makerCash     = 50_000_000_00 // paise, which is ₹5 crore
	makerShares   = 50_000
	traderCash    = 2_000_000_00 // paise, which is ₹20 lakh
	traderShares  = 2_000
)

// Options changes how busy the robots are.
type Options struct {
	Pace time.Duration // average time between a robot's actions, default 600ms
	Log  *slog.Logger
}

// Run opens the robots' accounts and trades until ctx ends.
func Run(ctx context.Context, ex Exchange, opts Options) {
	if opts.Pace <= 0 {
		opts.Pace = 600 * time.Millisecond
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	var wg sync.WaitGroup
	start := func(account uint64, cash, shares int64, act func(*robot)) {
		wg.Go(func() {
			b := &robot{ex: ex, ctx: ctx, account: account, run: time.Now().UnixNano()}
			amounts := make([]int64, len(engine.Symbols))
			for i := range amounts {
				amounts[i] = shares
			}
			for ctx.Err() == nil {
				if _, err := b.submit(engine.Command{Kind: engine.OpenAccount, Cash: cash, Shares: amounts}); err == nil {
					break
				}
				b.sleep(time.Second)
			}
			for ctx.Err() == nil {
				act(b)
				// Uneven gaps look more natural, and robots do not act in step.
				b.sleep(time.Duration(float64(opts.Pace) * (0.5 + rand.Float64())))
				if errors.Is(b.err, engine.ErrHalted) || errors.Is(b.err, engine.ErrClosed) {
					opts.Log.Info("robot stopped", "account", account, "reason", b.err)
					return
				}
				if b.err != nil { // busy: give the exchange some room
					b.err = nil
					b.sleep(time.Second)
				}
			}
		})
	}
	for i := range engine.Symbols {
		m := &maker{symbol: i}
		start(uint64(101+i), makerCash, makerShares, m.act)
	}
	for i := range randomTraders {
		start(uint64(201+i), traderCash, traderShares, tradeRandomly)
	}
	wg.Wait()
}

type robot struct {
	ex      Exchange
	ctx     context.Context
	account uint64
	run     int64 // makes order IDs unique across restarts
	n       int
	err     error // last problem that was not the robot's own fault
}

func (b *robot) sleep(d time.Duration) {
	select {
	case <-time.After(d):
	case <-b.ctx.Done():
	}
}

func (b *robot) submit(c engine.Command) (engine.Result, error) {
	c.Account = b.account
	r, err := b.ex.Submit(b.ctx, c)
	if err != nil {
		b.err = err
	}
	return r, err
}

func (b *robot) place(symbol int, side book.Side, price, qty int64) {
	b.n++
	c := engine.Command{Kind: engine.PlaceOrder, ClientID: fmt.Sprintf("bot-%x-%d", b.run, b.n), Symbol: symbol,
		Side: side, Type: book.Limit, Price: price, Qty: qty}
	if price == 0 {
		c.Type = book.Market
	}
	b.submit(c)
}

func (b *robot) cancel(id uint64) { b.submit(engine.Command{Kind: engine.CancelOrder, OrderID: id}) }

// view is what a robot looks at before it acts.
type view struct {
	bid, ask, last int64
	cash, shares   int64
	orders         []engine.Order // this robot's, for this symbol
}

func (b *robot) look(symbol int) (view, bool) {
	result := make(chan view, 1)
	err := b.ex.Read(b.ctx, func(s *engine.State) {
		var v view
		v.bid, _ = s.Best(symbol, book.Buy)
		v.ask, _ = s.Best(symbol, book.Sell)
		v.last = s.LastPrice(symbol)
		a, orders, ok := s.Account(b.account)
		if ok {
			v.cash, v.shares = a.Cash.Free, a.Shares[symbol].Total()
		}
		for _, o := range orders {
			if o.Symbol == symbol {
				v.orders = append(v.orders, o)
			}
		}
		result <- v
	})
	if err != nil {
		b.err = err
		return view{}, false
	}
	v := <-result
	if v.last == 0 {
		v.last = engine.Symbols[symbol].Reference
	}
	return v, true
}

// maker always offers to buy and to sell one symbol, a little below and a
// little above what it thinks is fair, and so earns the difference.
type maker struct {
	symbol int
	fair   float64
	drift  float64
}

func (m *maker) act(b *robot) {
	v, ok := b.look(m.symbol)
	if !ok {
		return
	}
	ref := float64(engine.Symbols[m.symbol].Reference)
	if m.fair == 0 {
		m.fair = float64(v.last)
	}
	// The fair price wanders with short trends and is gently pulled back.
	m.drift = 0.9*m.drift + rand.NormFloat64()*0.00008
	m.fair *= 1 + m.drift + rand.NormFloat64()*0.0004 + 0.002*(ref-m.fair)/ref
	m.fair = min(max(m.fair, ref/3), ref*3)
	// Holding too many shares means asking for less, so that they sell.
	skew := float64(v.shares-makerShares) / makerShares * 0.02
	middle := m.fair * (1 - skew)

	step := max(1, int64(math.Round(ref*0.0008)))
	want := map[book.Side]map[int64]bool{book.Buy: {}, book.Sell: {}}
	bottom := int64(middle/float64(step)) * step // prices sit on a grid of steps
	for i := range int64(makerLevels) {
		want[book.Buy][max(1, bottom-i*step)] = true
		want[book.Sell][bottom+(i+2)*step] = true
	}
	// Keep orders that are still at a wanted price and cancel the rest first.
	for _, o := range v.orders {
		if want[o.Side][o.Price] {
			delete(want[o.Side], o.Price)
		} else {
			b.cancel(o.ID)
		}
	}
	for side, prices := range want {
		for price := range prices {
			b.place(m.symbol, side, price, 5+rand.Int64N(60))
		}
	}
}

// tradeRandomly sends one random order and tidies up old ones.
func tradeRandomly(b *robot) {
	symbol := rand.IntN(len(engine.Symbols))
	v, ok := b.look(symbol)
	if !ok {
		return
	}
	if len(v.orders) > 12 {
		b.cancel(v.orders[rand.IntN(len(v.orders))].ID)
	}
	side := book.Side(1 + rand.IntN(2))
	qty := 1 + rand.Int64N(25)
	if v.shares < qty*4 { // running low on one thing means trading for more of it
		side = book.Buy
	} else if v.cash < v.last*qty*4 {
		side = book.Sell
	}
	if rand.IntN(100) < 55 {
		b.place(symbol, side, 0, qty) // market order
		return
	}
	offset := int64(math.Abs(rand.NormFloat64()) * 0.004 * float64(v.last))
	price := v.last - offset
	if side == book.Sell {
		price = v.last + offset
	}
	b.place(symbol, side, max(1, price), qty)
}
