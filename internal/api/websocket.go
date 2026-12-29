package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"stockexchange/internal/engine"
	"stockexchange/internal/feed"
	"stockexchange/internal/history"
)

const (
	writeWait = 10 * time.Second // a viewer that takes longer is cut off
	pingEvery = 20 * time.Second
)

// counter limits how many things a key has open at once.
type counter struct {
	max int
	mu  sync.Mutex
	n   map[string]int
}

func newCounter(max int) *counter { return &counter{max: max, n: map[string]int{}} }

func (c *counter) add(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n[key] >= c.max {
		return false
	}
	c.n[key]++
	return true
}

func (c *counter) done(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n[key]--; c.n[key] <= 0 {
		delete(c.n, key)
	}
}

func (s *server) websocket(w http.ResponseWriter, r *http.Request) {
	if !s.sockets.allow(address(r)) {
		tooMany(w)
		return
	}
	u, session, err := s.user(r)
	if err != nil && !errors.Is(err, history.ErrNotFound) {
		s.internal(w, err)
		return
	}
	key := "address " + address(r)
	if u.Account != 0 {
		key = "account " + strconv.FormatUint(u.Account, 10)
	}
	if !s.NoLimits {
		if !s.conns.add(key) {
			tooMany(w)
			return
		}
		defer s.conns.done(key)
	}

	// Accept refuses connections whose Origin is a different site.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already answered
	}
	defer conn.CloseNow()
	conn.SetReadLimit(512)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := feed.NewClient(u.Account, session, func(string) { cancel() })
	s.Hub.Add(client)
	defer s.Hub.Remove(client)

	go func() {
		defer cancel()
		s.readViewer(ctx, conn, client)
	}()

	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			conn.Close(websocket.StatusGoingAway, "")
			return
		case b := <-client.Send:
			if write(ctx, conn, b) != nil {
				return
			}
		case <-ping.C:
			wait, stop := context.WithTimeout(ctx, writeWait)
			err := conn.Ping(wait)
			stop()
			if err != nil {
				return
			}
		}
	}
}

func write(ctx context.Context, conn *websocket.Conn, b []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, b)
}

// readViewer handles the only thing a viewer may send: which symbol to watch.
func (s *server) readViewer(ctx context.Context, conn *websocket.Conn, client *feed.Client) {
	limit := newLimiter(5, 20)
	for {
		_, b, err := conn.Read(ctx)
		if err != nil || !limit.allow("") {
			return
		}
		var m struct{ Type, Symbol string }
		if json.Unmarshal(b, &m) != nil || m.Type != "subscribe" {
			return
		}
		symbol, ok := engine.SymbolIndex(m.Symbol)
		if !ok {
			return
		}
		s.Hub.Subscribe(client, symbol)
	}
}
