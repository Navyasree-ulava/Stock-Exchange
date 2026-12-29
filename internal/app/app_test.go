package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"stockexchange/internal/engine"
	"stockexchange/internal/wire"
)

type site struct {
	*testing.T
	app *App
	srv *httptest.Server
}

func start(t *testing.T, cfg Config) *site {
	t.Helper()
	if cfg.Dir == "" {
		cfg.Dir = t.TempDir()
	}
	a, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &site{T: t, app: a, srv: httptest.NewServer(a.Handler)}
	t.Cleanup(s.stop)
	return s
}

func (s *site) stop() {
	if s.app == nil {
		return
	}
	s.srv.CloseClientConnections()
	if err := s.app.Close(); err != nil {
		s.Error(err)
	}
	s.srv.Close()
	s.app = nil
}

type person struct {
	s    *site
	http *http.Client
	n    int
	name string
}

func (s *site) visitor() *person {
	jar, _ := cookiejar.New(nil)
	return &person{s: s, http: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

func (s *site) signup(name string) *person {
	s.Helper()
	p := s.visitor()
	p.name = name
	p.want(201, "POST", "/api/signup", map[string]string{"username": name, "password": "correct horse"}, nil)
	return p
}

func (p *person) do(method, path string, body, out any) (int, string) {
	p.s.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, p.s.srv.URL+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := p.http.Do(req)
	if err != nil {
		p.s.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			p.s.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
	return res.StatusCode, string(b)
}

func (p *person) want(status int, method, path string, body, out any) {
	p.s.Helper()
	if got, text := p.do(method, path, body, out); got != status {
		p.s.Fatalf("%s %s: got %d, want %d: %s", method, path, got, status, text)
	}
}

type orderReply struct {
	Order     wire.Order
	Duplicate bool
}

func (p *person) order(side string, price, qty int64) wire.Order {
	p.s.Helper()
	p.n++
	kind := "limit"
	if price == 0 {
		kind = "market"
	}
	var r orderReply
	p.want(201, "POST", "/api/orders", map[string]any{"clientOrderId": fmt.Sprintf("%s-%d", p.name, p.n), "symbol": "NOVA",
		"side": side, "type": kind, "price": price, "qty": qty}, &r)
	return r.Order
}

type me struct {
	Username string
	Account  wire.Account
	Orders   []wire.Order
}

func (p *person) me() (m me) {
	p.s.Helper()
	p.want(200, "GET", "/api/me", nil, &m)
	return m
}

// viewer is a small copy of what the website does with live messages.
type viewer struct {
	t       *testing.T
	conn    *websocket.Conn
	seq     uint64
	bids    map[int64]int64
	asks    map[int64]int64
	trades  []wire.Trade
	orders  []wire.Order
	account *wire.Account
	all     []string
	resyncs int
}

type message struct {
	Type    string
	Seq     uint64
	Bids    []wire.Level
	Asks    []wire.Level
	Trades  []wire.Trade
	Orders  []wire.Order
	Account *wire.Account
}

func (p *person) dial(header http.Header) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(p.s.srv.URL, "http")+"/ws",
		&websocket.DialOptions{HTTPClient: &http.Client{Jar: p.http.Jar}, HTTPHeader: header})
}

func (p *person) watch() *viewer {
	p.s.Helper()
	c, _, err := p.dial(nil)
	if err != nil {
		p.s.Fatal(err)
	}
	c.SetReadLimit(1 << 20)
	p.s.Cleanup(func() { c.CloseNow() })
	v := &viewer{t: p.s.T, conn: c}
	v.subscribe()
	v.until("the first book", func() bool { return v.bids != nil })
	return v
}

func (v *viewer) subscribe() {
	if err := v.conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"subscribe","symbol":"NOVA"}`)); err != nil {
		v.t.Fatal(err)
	}
}

func (v *viewer) read() (message, string) {
	v.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := v.conn.Read(ctx)
	if err != nil {
		v.t.Fatal(err)
	}
	var m message
	if err := json.Unmarshal(b, &m); err != nil {
		v.t.Fatal(err)
	}
	return m, string(b)
}

func (v *viewer) handle(m message, raw string) {
	v.all = append(v.all, raw)
	switch m.Type {
	case "book":
		v.seq, v.bids, v.asks = m.Seq, map[int64]int64{}, map[int64]int64{}
	case "delta":
		if v.bids == nil {
			return
		}
		if m.Seq != v.seq+1 { // a message is missing, so ask for the full book
			v.bids, v.asks = nil, nil
			v.resyncs++
			v.subscribe()
			return
		}
		v.seq = m.Seq
	case "trades":
		v.trades = append(v.trades, m.Trades...)
	case "orders":
		v.orders = append(v.orders, m.Orders...)
	case "account":
		v.account = m.Account
	}
	for side, levels := range map[*map[int64]int64][]wire.Level{&v.bids: m.Bids, &v.asks: m.Asks} {
		for _, l := range levels {
			if l[1] == 0 {
				delete(*side, l[0])
			} else {
				(*side)[l[0]] = l[1]
			}
		}
	}
}

func (v *viewer) until(what string, ok func() bool) {
	v.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			v.t.Fatalf("never saw %s", what)
		}
		v.handle(v.read())
	}
}

func TestTradeReachesTwoViewersAndOnlyOwnersSeeTheirOrders(t *testing.T) {
	t.Parallel()
	s := start(t, Config{})
	alice, bob, guest := s.signup("alice"), s.signup("bob"), s.visitor()
	va, vb, vg := alice.watch(), bob.watch(), guest.watch()

	ask := alice.order("sell", 9800, 10)
	bid := bob.order("buy", 10000, 4)
	if bid.Status != "filled" || bid.Cost != 4*9800 {
		t.Fatalf("%+v", bid)
	}
	for _, v := range []*viewer{va, vb, vg} {
		v.until("the trade", func() bool { return len(v.trades) == 1 })
		if tr := v.trades[0]; tr.Price != 9800 || tr.Qty != 4 || tr.Side != "buy" {
			t.Fatalf("%+v", tr)
		}
		v.until("6 left at 9800", func() bool { return v.asks[9800] == 6 })
	}
	va.until("Alice's own order", func() bool { return len(va.orders) > 0 && va.orders[len(va.orders)-1].Filled == 4 })
	va.until("Alice's money", func() bool { return va.account != nil && va.account.Cash.Free == 100_000_000+4*9800 })
	vb.until("Bob's money", func() bool { return vb.account != nil && vb.account.Shares["NOVA"].Free == 504 })
	for _, o := range va.orders {
		if o.ID != ask.ID {
			t.Fatalf("Alice was sent someone else's order %+v", o)
		}
	}
	for _, o := range vb.orders {
		if o.ID != bid.ID {
			t.Fatalf("Bob was sent someone else's order %+v", o)
		}
	}
	for _, raw := range vg.all {
		if strings.Contains(raw, `"account"`) || strings.Contains(raw, `"orders"`) {
			t.Fatalf("a guest got a private message: %s", raw)
		}
	}
}

func TestViewerThatMissesAMessageRecovers(t *testing.T) {
	t.Parallel()
	s := start(t, Config{})
	alice := s.signup("alice")
	v := alice.watch()
	for i := range int64(5) {
		alice.order("buy", 9000+i, 1+i)
	}
	v.until("five bids", func() bool { return len(v.bids) == 5 })

	alice.order("sell", 9900, 7)
	for { // lose exactly one change
		if m, _ := v.read(); m.Type == "delta" {
			break
		}
	}
	if len(v.asks) != 0 {
		t.Fatal("the change was not lost")
	}
	alice.order("buy", 9100, 3)
	v.until("the correct book", func() bool { return v.bids != nil && v.bids[9100] == 3 && v.asks[9900] == 7 })
	if v.resyncs != 1 {
		t.Fatalf("asked for the full book %d times, want 1", v.resyncs)
	}
	var book struct{ Bids, Asks []wire.Level }
	alice.want(200, "GET", "/api/book/NOVA", nil, &book)
	want := map[int64]int64{}
	for _, l := range book.Bids {
		want[l[0]] = l[1]
	}
	if !reflect.DeepEqual(v.bids, want) || len(book.Asks) != 1 {
		t.Fatalf("got %v, want %v", v.bids, want)
	}
}

func TestFrozenViewerDoesNotSlowOrders(t *testing.T) {
	t.Parallel()
	s := start(t, Config{NoLimits: true})
	alice := s.signup("alice")
	measure := func() time.Duration {
		began := time.Now()
		for i := range int64(100) {
			alice.order("buy", 5000+i, 1)
		}
		return time.Since(began) / 100
	}
	before := measure()
	// These connect, ask for data and then never read anything.
	for range 20 {
		c, err := net.Dial("tcp", s.srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.(*net.TCPConn).SetReadBuffer(1024)
		fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
		text := `{"type":"subscribe","symbol":"NOVA"}`
		c.Write(append([]byte{0x81, 0x80 | byte(len(text)), 0, 0, 0, 0}, text...)) // a masked frame with a zero mask
	}
	for deadline := time.Now().Add(5 * time.Second); s.app.Hub.Viewers() < 20; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("only %d viewers connected", s.app.Hub.Viewers())
		}
	}
	after := measure()
	t.Logf("average order: %v alone, %v with 20 frozen viewers", before, after)
	if after > 3*before+20*time.Millisecond {
		t.Fatal("frozen viewers slowed the exchange down")
	}
}

func TestUsersCannotTouchEachOthersOrders(t *testing.T) {
	t.Parallel()
	s := start(t, Config{})
	alice, bob, guest := s.signup("alice"), s.signup("bob"), s.visitor()
	o := alice.order("buy", 100, 5)
	path := fmt.Sprintf("/api/orders/%d", o.ID)

	bob.want(404, "DELETE", path, nil, nil)
	guest.want(401, "DELETE", path, nil, nil)
	guest.want(401, "GET", "/api/me", nil, nil)
	guest.want(401, "GET", "/api/orders", nil, nil)
	guest.want(401, "GET", "/api/my/trades", nil, nil)
	if m := bob.me(); len(m.Orders) != 0 || m.Account.Cash.Locked != 0 {
		t.Fatalf("Bob sees %+v", m)
	}
	if m := alice.me(); len(m.Orders) != 1 || m.Account.Cash.Locked != 500 {
		t.Fatalf("Alice sees %+v", m)
	}
	alice.want(200, "DELETE", path, nil, nil)
	alice.want(404, "DELETE", path, nil, nil)

	waitHistory(t, s.app)
	var list struct{ Orders []wire.Order }
	bob.want(200, "GET", "/api/orders", nil, &list)
	if len(list.Orders) != 0 {
		t.Fatalf("Bob sees %+v", list)
	}
	alice.want(200, "GET", "/api/orders", nil, &list)
	if len(list.Orders) != 1 || list.Orders[0].Status != "cancelled" {
		t.Fatalf("Alice sees %+v", list)
	}
}

func waitHistory(t *testing.T, a *App) {
	t.Helper()
	target := a.Engine.Seq() // robots may keep trading, so do not chase the newest
	for deadline := time.Now().Add(30 * time.Second); a.History.Seq() < target; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("history is at %d, want %d", a.History.Seq(), target)
		}
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	s := start(t, Config{})
	alice := s.signup("Alice")
	creds := func(u, p string) map[string]string { return map[string]string{"username": u, "password": p} }
	v := s.visitor()
	v.want(409, "POST", "/api/signup", creds("alice", "correct horse"), nil)
	v.want(400, "POST", "/api/signup", creds("a b", "correct horse"), nil)
	v.want(400, "POST", "/api/signup", creds("carol", "short"), nil)
	v.want(401, "POST", "/api/login", creds("alice", "wrong horse"), nil)
	v.want(401, "POST", "/api/login", creds("nobody", "correct horse"), nil)
	v.want(200, "POST", "/api/login", creds("alice", "correct horse"), nil)
	if m := v.me(); m.Username != "Alice" || m.Account.Cash.Free != 100_000_000 || m.Account.Shares["PIXEL"].Free != 500 {
		t.Fatalf("%+v", m)
	}

	watching := v.watch()
	v.want(204, "POST", "/api/logout", nil, nil)
	v.want(401, "GET", "/api/me", nil, nil)
	alice.me() // the other login still works
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := watching.conn.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("logging out must close the live connection")
			}
			break
		}
	}

	res, err := http.Post(s.srv.URL+"/api/login", "application/json", strings.NewReader(`{"username":"alice","password":"correct horse"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	c := res.Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie is not protected: %+v", c)
	}
	raw, _ := os.ReadFile(filepath.Join(s.app.History.Dir(), "history.db"))
	wal, _ := os.ReadFile(filepath.Join(s.app.History.Dir(), "history.db-wal"))
	if all := append(raw, wal...); bytes.Contains(all, []byte("correct horse")) || bytes.Contains(all, []byte(c.Value)) || !bytes.Contains(all, []byte("argon2id")) {
		t.Fatal("the database must hold hashes only")
	}
}

func TestBadInputAndOtherSites(t *testing.T) {
	t.Parallel()
	s := start(t, Config{})
	alice := s.signup("alice")
	order := func(change func(map[string]any)) map[string]any {
		o := map[string]any{"clientOrderId": "x", "symbol": "NOVA", "side": "buy", "type": "limit", "price": 100, "qty": 1}
		change(o)
		return o
	}
	for name, body := range map[string]any{
		"symbol":         order(func(o map[string]any) { o["symbol"] = "AAPL" }),
		"side":           order(func(o map[string]any) { o["side"] = "hold" }),
		"type":           order(func(o map[string]any) { o["type"] = "stop" }),
		"zero quantity":  order(func(o map[string]any) { o["qty"] = 0 }),
		"negative price": order(func(o map[string]any) { o["price"] = -1 }),
		"decimal price":  order(func(o map[string]any) { o["price"] = 1.5 }),
		"huge quantity":  order(func(o map[string]any) { o["qty"] = 1 << 40 }),
		"no client ID":   order(func(o map[string]any) { delete(o, "clientOrderId") }),
		"unknown field":  order(func(o map[string]any) { o["account"] = 1 }),
		"market price":   order(func(o map[string]any) { o["type"] = "market" }),
	} {
		if got, text := alice.do("POST", "/api/orders", body, nil); got != 400 {
			t.Errorf("%s: got %d %s", name, got, text)
		}
	}
	alice.want(413, "POST", "/api/orders", order(func(o map[string]any) { o["clientOrderId"] = strings.Repeat("x", 10_000) }), nil)
	alice.want(422, "POST", "/api/orders", order(func(o map[string]any) { o["price"], o["qty"] = 1_000_000_000, 1 }), nil)
	alice.want(404, "GET", "/api/nothing", nil, nil)
	alice.want(400, "GET", "/api/candles/NOVA?interval=2m", nil, nil)

	send := func(header, value, contentType string) int {
		b, _ := json.Marshal(order(func(map[string]any) {}))
		req, _ := http.NewRequest("POST", s.srv.URL+"/api/orders", bytes.NewReader(b))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set(header, value)
		res, err := alice.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := send("Origin", "https://evil.example", "application/json"); got != 403 {
		t.Errorf("another site could place an order: %d", got)
	}
	if got := send("X-Test", "1", "text/plain"); got != 415 {
		t.Errorf("text/plain was accepted: %d", got)
	}
	if _, res, err := alice.dial(http.Header{"Origin": {"https://evil.example"}}); err == nil || res.StatusCode != 403 {
		t.Errorf("another site could open a live connection: %v", err)
	}
}

func TestRepeatedOrderAfterRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := start(t, Config{Dir: dir})
	alice := s.signup("alice")
	body := map[string]any{"clientOrderId": "once", "symbol": "NOVA", "side": "buy", "type": "limit", "price": 100, "qty": 3}
	var first, again orderReply
	alice.want(201, "POST", "/api/orders", body, &first)
	alice.want(200, "POST", "/api/orders", body, &again)
	s.stop()

	s2 := start(t, Config{Dir: dir})
	alice.s = s2
	base, _ := http.NewRequest("GET", s2.srv.URL, nil)
	old, _ := http.NewRequest("GET", s.srv.URL, nil)
	alice.http.Jar.SetCookies(base.URL, alice.http.Jar.Cookies(old.URL))
	var restarted orderReply
	alice.want(200, "POST", "/api/orders", body, &restarted)
	if !restarted.Duplicate || restarted.Order != first.Order || again.Order != first.Order {
		t.Fatalf("got %+v and %+v, want %+v", again, restarted, first)
	}
	if m := alice.me(); len(m.Orders) != 1 || m.Account.Cash.Locked != 300 {
		t.Fatalf("%+v", m)
	}
	body["qty"] = 4
	alice.want(409, "POST", "/api/orders", body, nil)
}

func TestRateLimit(t *testing.T) {
	t.Parallel()
	s := start(t, Config{})
	alice := s.signup("alice")
	seen := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	// All at once. One after another, a slow disk would leave enough time
	// between them for the limit to refill.
	for range 100 {
		wg.Go(func() {
			req, _ := http.NewRequest("DELETE", s.srv.URL+"/api/orders/12345", nil)
			res, err := alice.http.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			res.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			seen[res.StatusCode]++
		})
	}
	wg.Wait()
	if seen[404] < 60 || seen[429] < 10 {
		t.Fatalf("%v", seen)
	}
}

func TestHistoryCatchesUp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := start(t, Config{Dir: dir, KeepLog: true})
	alice, bob := s.signup("alice"), s.signup("bob")
	copyDB := func(from, to string) {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			os.Remove(filepath.Join(to, "history.db"+suffix))
			if b, err := os.ReadFile(filepath.Join(from, "history.db"+suffix)); err == nil {
				os.WriteFile(filepath.Join(to, "history.db"+suffix), b, 0o644)
			}
		}
	}
	for range 5 {
		alice.order("sell", 9800, 2)
		bob.order("buy", 9900, 2)
	}
	s.stop()
	old := t.TempDir()
	copyDB(dir, old) // history as it was at this moment

	s = start(t, Config{Dir: dir, KeepLog: true})
	for i := range 40 {
		eng := s.app.Engine
		for _, side := range []engine.Command{{Account: 7}, {Account: 8}} {
			side.Kind, side.Cash, side.Shares = engine.OpenAccount, 1_000_000, []int64{1000, 0, 0}
			eng.Submit(context.Background(), side)
		}
		c := engine.Command{Kind: engine.PlaceOrder, Account: uint64(7 + i%2), ClientID: fmt.Sprint(i), Side: 1, Type: 1, Price: 9700, Qty: 1}
		if i%2 == 1 {
			c.Side = 2
		}
		if _, err := eng.Submit(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	waitHistory(t, s.app)
	want := dump(t, s.app)
	s.stop()

	copyDB(old, dir) // go back in time, as if the last writes never arrived
	s = start(t, Config{Dir: dir, KeepLog: true})
	if s.app.Recovery.CaughtUp == 0 {
		t.Fatal("history was not behind, so this tests nothing")
	}
	if got := dump(t, s.app); got != want {
		t.Fatalf("history is different after catching up\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(want, "9700") || !strings.Contains(want, "9800") {
		t.Fatalf("not enough trades in %s", want)
	}
}

func dump(t *testing.T, a *App) string {
	t.Helper()
	ctx := context.Background()
	trades, err1 := a.History.Trades(ctx, 0, 1000)
	candles, last, err2 := a.History.Candles(ctx, 0, 60_000, 1000)
	orders, err3 := a.History.Orders(ctx, 7, 1<<60, 1000)
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatal(err1, err2, err3)
	}
	return fmt.Sprint(a.History.Seq(), trades, candles, last, orders)
}

func TestDeletedHistoryIsRebuilt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := start(t, Config{Dir: dir, KeepLog: true})
	alice, bob := s.signup("alice"), s.signup("bob")
	alice.order("sell", 9800, 2)
	bob.order("buy", 9900, 2)
	waitHistory(t, s.app)
	want := dump(t, s.app)
	s.stop()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(filepath.Join(dir, "history.db"+suffix))
	}
	if got := dump(t, start(t, Config{Dir: dir, KeepLog: true}).app); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestRobotsTradeAndFollowTheRules(t *testing.T) {
	t.Parallel()
	s := start(t, Config{Bots: true, BotPace: 20 * time.Millisecond, SnapshotEvery: 100})
	deadline := time.Now().Add(time.Minute) // a slow disk needs a while
	for {
		time.Sleep(200 * time.Millisecond)
		var problem error
		busy := true
		if err := s.app.Engine.Read(context.Background(), func(st *engine.State) {
			problem = st.Check()
			for i := range engine.Symbols {
				busy = busy && st.LastPrice(i) > 0
			}
			busy = busy && st.Seq() > 300
		}); err != nil || problem != nil {
			t.Fatal(err, problem)
		}
		if busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("robots only sent %d commands", s.app.Engine.Seq())
		}
	}
	waitHistory(t, s.app)
	c, _, err := s.app.History.Candles(context.Background(), 0, 10_000, 100)
	if err != nil || len(c) == 0 {
		t.Fatal("no candles", err)
	}
	for _, k := range c {
		if k.Low > min(k.Open, k.Close) || k.High < max(k.Open, k.Close) || k.Volume <= 0 {
			t.Fatalf("impossible candle %+v", k)
		}
	}
}
