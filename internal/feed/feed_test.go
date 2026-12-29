package feed

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"stockexchange/internal/book"
	"stockexchange/internal/engine"
)

// direct answers reads at once, without an engine goroutine.
type direct struct{ s *engine.State }

func (d direct) Read(_ context.Context, fn func(*engine.State)) error { fn(d.s); return nil }

func setup(t *testing.T) (*Hub, *engine.State, func(price int64) engine.Update) {
	t.Helper()
	s := engine.NewState()
	s.Apply(1, 1, engine.Command{Kind: engine.OpenAccount, Account: 1, Cash: 1 << 40, Shares: []int64{0, 0, 0}})
	h := NewHub(slog.New(slog.DiscardHandler))
	h.engine = direct{s}
	h.reload()
	n := 0
	return h, s, func(price int64) engine.Update {
		n++
		_, u := s.Apply(s.Seq()+1, 1, engine.Command{Kind: engine.PlaceOrder, Account: 1, ClientID: string(rune('!' + n)),
			Side: book.Buy, Type: book.Limit, Price: price, Qty: 1})
		return u
	}
}

func (h *Hub) connect(symbol int) (*Client, *string) {
	closed := new(string)
	c := NewClient(0, "", func(why string) { *closed = why })
	h.Add(c)
	(<-h.calls)()
	h.Subscribe(c, symbol)
	(<-h.calls)()
	return c, closed
}

func TestSlowViewerIsDisconnected(t *testing.T) {
	h, _, order := setup(t)
	_, slowClosed := h.connect(0)
	fast, fastClosed := h.connect(0)
	for i := range int64(80) {
		h.apply(order(i + 1))
		for range 5 { // five messages about each change, to fill the buffer sooner
			h.symbols[0].dirty[book.Buy][i+1] = true
			h.flush()
		}
		for len(fast.Send) > 0 {
			<-fast.Send
		}
	}
	if *slowClosed == "" || *fastClosed != "" {
		t.Fatalf("slow viewer closed: %q, fast viewer closed: %q", *slowClosed, *fastClosed)
	}
	if h.Viewers() != 1 {
		t.Fatalf("%d viewers left", h.Viewers())
	}
}

func TestHubReloadsAfterMissingUpdates(t *testing.T) {
	h, _, order := setup(t)
	c, _ := h.connect(0)
	h.apply(order(10))
	h.flush()
	order(20) // never reaches the hub
	h.apply(order(30))
	if !h.stale {
		t.Fatal("the gap was not noticed")
	}
	for len(c.Send) > 0 {
		<-c.Send
	}
	h.reload()
	var m bookMsg
	if err := json.Unmarshal(<-c.Send, &m); err != nil {
		t.Fatal(err)
	}
	if m.Type != "book" || len(m.Bids) != 3 || m.Bids[0][0] != 30 {
		t.Fatalf("%+v", m)
	}
}

func TestPublishNeverWaits(t *testing.T) {
	h, _, order := setup(t)
	u := []engine.Update{order(5)}
	for range cap(h.updates) + 10 {
		h.Publish(u)
	}
	if !h.missed.Load() {
		t.Fatal("the hub does not know it missed something")
	}
}
