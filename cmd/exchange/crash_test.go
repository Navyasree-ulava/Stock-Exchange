package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stockexchange/internal/engine"
	"stockexchange/internal/history"
	"stockexchange/internal/wire"
)

// The real server program is killed 100 times while orders are flowing. The
// kills are split over four separate exchanges that run at the same time.
const (
	groups        = 4
	killsPerGroup = 25
	users         = 6
	senders       = 4 // goroutines per user
)

func TestForcedKillsLoseNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about a minute")
	}
	exe := filepath.Join(t.TempDir(), "exchange-under-test.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for g := range groups {
		t.Run(fmt.Sprint("group ", g+1), func(t *testing.T) {
			t.Parallel()
			c := &crasher{T: t, exe: exe, dir: t.TempDir(), rng: rand.New(rand.NewPCG(uint64(g), 7)), sent: map[string]*sent{}}
			c.run()
		})
	}
}

// sent is what one client knows about an order it sent.
type sent struct {
	user      int
	body      map[string]any
	confirmed bool
	order     wire.Order
	cancelled bool // a cancel was confirmed
}

type crasher struct {
	*testing.T
	exe, dir, url string
	rng           *rand.Rand
	cmd           *exec.Cmd
	output        *output
	people        []*http.Client

	answers atomic.Int64 // orders confirmed so far
	mu      sync.Mutex
	sent    map[string]*sent // by client order ID
}

// output collects what the server prints, and can be read while it runs.
type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(b)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func (c *crasher) launch() {
	c.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	c.url, c.output = "http://"+addr, &output{}
	c.cmd = exec.Command(c.exe, "-addr", addr, "-data", c.dir, "-bots=false", "-no-limits", "-keep-log", "-snapshot-every", "300")
	c.cmd.Stderr = c.output
	if err := c.cmd.Start(); err != nil {
		c.Fatal(err)
	}
}

func (c *crasher) waitReady() {
	c.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		if res, err := http.Get(c.url + "/healthz"); err == nil {
			res.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			c.kill()
			c.Fatalf("the server did not start:\n%s", c.output)
		}
	}
}

func (c *crasher) kill() {
	c.cmd.Process.Kill()
	c.cmd.Wait()
}

type reply struct {
	Order     wire.Order
	Duplicate bool
	Error     struct{ Code string }
}

// send returns status 0 if no complete answer came back.
func (c *crasher) send(user int, method, path string, body any) (int, reply) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.url+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	res, err := c.people[user].Do(req)
	if err != nil {
		return 0, reply{}
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	var r reply
	if err != nil || json.Unmarshal(text, &r) != nil {
		return 0, reply{}
	}
	return res.StatusCode, r
}

func (c *crasher) run() {
	for range users {
		jar, _ := cookiejar.New(nil)
		c.people = append(c.people, &http.Client{Jar: jar, Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: senders}})
	}
	c.launch()
	defer func() { c.kill() }()
	c.waitReady()
	for u := range users {
		if status, _ := c.send(u, "POST", "/api/signup", map[string]string{"username": fmt.Sprint("user", u), "password": "password123"}); status != 201 {
			c.Fatalf("sign up gave %d\n%s", status, c.output)
		}
	}

	confirmed, unanswered, torn := 0, 0, 0
	for round := range killsPerGroup {
		ids := c.trade(round, int64(15+c.rng.IntN(250)), time.Duration(c.rng.IntN(20_000))*time.Microsecond)
		if c.rng.IntN(5) == 0 { // also crash while recovering from a crash
			c.launch()
			time.Sleep(time.Duration(c.rng.IntN(60)) * time.Millisecond)
			c.kill()
		}
		c.launch()
		c.waitReady()
		if strings.Contains(c.output.String(), "unfinished record") {
			torn++
		}
		ok, unknown := c.verify(ids)
		confirmed += ok
		unanswered += unknown
	}
	c.kill()
	c.inspect()
	c.Logf("%d kills, %d orders confirmed before a kill and all kept, %d without an answer and safely sent again, %d torn records",
		killsPerGroup, confirmed, unanswered, torn)
	if confirmed < killsPerGroup*10 || unanswered == 0 {
		c.Error("there was too little traffic for this to prove anything")
	}
}

// trade sends orders and cancels from many goroutines, and kills the server
// in the middle of it: after a number of confirmed orders, so that slow disks
// see enough traffic too, plus a random moment.
func (c *crasher) trade(round int, orders int64, extra time.Duration) []string {
	enough := c.answers.Load() + orders
	var ids []string
	var wg sync.WaitGroup
	for n := range users * senders {
		user := n % users
		rng := rand.New(rand.NewPCG(c.rng.Uint64(), 1))
		wg.Go(func() {
			var last *sent
			for i := 0; ; i++ {
				if last != nil && rng.IntN(4) == 0 {
					status, _ := c.send(user, "DELETE", fmt.Sprintf("/api/orders/%d", last.order.ID), nil)
					if status == 0 {
						return
					}
					last.cancelled = true // confirmed, or it was already finished
					last = nil
					continue
				}
				id := fmt.Sprintf("%d-%d-%d", round, n, i)
				s := &sent{user: user, body: map[string]any{"clientOrderId": id, "symbol": []string{"NOVA", "ORBIT", "PIXEL"}[rng.IntN(3)],
					"side": []string{"buy", "sell"}[rng.IntN(2)], "type": "limit", "price": 95 + rng.IntN(11), "qty": 1 + rng.IntN(5)}}
				c.mu.Lock()
				c.sent[id] = s
				ids = append(ids, id)
				c.mu.Unlock()
				status, r := c.send(user, "POST", "/api/orders", s.body)
				if status == 0 {
					return
				}
				if status != 201 && status != 422 {
					c.Errorf("order gave %d %+v", status, r)
					return
				}
				s.confirmed, s.order = true, r.Order
				c.answers.Add(1)
				if r.Order.Status == "open" {
					last = s
				}
			}
		})
	}
	for deadline := time.Now().Add(30 * time.Second); c.answers.Load() < enough && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(extra)
	c.kill()
	wg.Wait()
	return ids
}

// verify sends every order of the round again with the same client order ID.
func (c *crasher) verify(ids []string) (confirmed, unknown int) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	next := make(chan string)
	for range 16 {
		wg.Go(func() {
			for id := range next {
				s := c.sent[id]
				status, r := c.send(s.user, "POST", "/api/orders", s.body)
				if status != 200 && status != 201 && status != 422 {
					c.Errorf("sending %s again gave %d %+v", id, status, r)
					continue
				}
				mu.Lock()
				if s.confirmed {
					confirmed++
					if status == 201 || r.Order != s.order {
						c.Errorf("confirmed order %s was lost or changed\nbefore %+v\nafter  %+v", id, s.order, r.Order)
					}
				} else {
					unknown++
					s.confirmed, s.order = true, r.Order
				}
				mu.Unlock()
			}
		})
	}
	for _, id := range ids {
		next <- id
	}
	close(next)
	wg.Wait()
	return confirmed, unknown
}

// inspect replays the complete log and compares it with what clients saw.
func (c *crasher) inspect() {
	c.Helper()
	created := map[string]uint64{}
	final := map[uint64]engine.Order{}
	trades := 0
	replay := func(seen func(engine.Update)) string {
		store, state, _, err := engine.OpenStore(engine.StoreOptions{Dir: c.dir, KeepLog: true,
			HistorySeq: func() uint64 { return 0 }, CatchUp: func(u engine.Update) error { seen(u); return nil }})
		if err != nil {
			c.Fatal(err)
		}
		defer store.Close()
		return state.Hash()
	}
	full := replay(func(u engine.Update) {
		trades += len(u.Trades)
		for _, o := range u.Orders {
			if first, ok := created[o.ClientID]; ok && first != o.ID {
				c.Errorf("client order %s became two orders, %d and %d", o.ClientID, first, o.ID)
			}
			created[o.ClientID] = o.ID
			final[o.ID] = o
		}
	})
	if again := replay(func(engine.Update) {}); again != full {
		c.Error("replaying the same log twice gave different states")
	}
	store, state, rec, err := engine.OpenStore(engine.StoreOptions{Dir: c.dir, KeepLog: true})
	if err != nil {
		c.Fatal(err)
	}
	if rec.SnapshotSeq == 0 || state.Hash() != full {
		c.Errorf("recovery from snapshot %d does not match the full replay", rec.SnapshotSeq)
	}
	store.Close()

	if len(created) != len(c.sent) {
		c.Errorf("the log has %d orders, clients sent %d", len(created), len(c.sent))
	}
	for id, s := range c.sent {
		if created[id] != s.order.ID {
			c.Errorf("order %s has number %d in the log, but the client was told %d", id, created[id], s.order.ID)
		}
		if s.cancelled && final[s.order.ID].Status == engine.Open {
			c.Errorf("order %s was cancelled, but is waiting again", id)
		}
	}

	// History went through the same crashes. Start the server once more, so
	// that it catches up, and compare.
	c.launch()
	c.waitReady()
	c.kill()
	db, err := history.Open(filepath.Join(c.dir, "history.db"), nil)
	if err != nil {
		c.Fatal(err)
	}
	defer db.Close()
	stored := 0
	for i := range engine.Symbols {
		list, err := db.Trades(c.Context(), i, 1<<30)
		if err != nil {
			c.Fatal(err)
		}
		stored += len(list)
	}
	if stored != trades || trades == 0 {
		c.Errorf("history has %d trades, the log has %d", stored, trades)
	}
}

func TestDamagedLogStopsTheServer(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "exchange-under-test.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	dir := t.TempDir()
	store, state, _, err := engine.OpenStore(engine.StoreOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	e := engine.Start(engine.Config{State: state, Log: store})
	for i := range uint64(20) {
		if _, err := e.Submit(t.Context(), engine.Command{Kind: engine.OpenAccount, Account: i + 1, Shares: []int64{0, 0, 0}}); err != nil {
			t.Fatal(err)
		}
	}
	e.Close()
	store.Close()
	files, _ := filepath.Glob(filepath.Join(dir, "log", "wal-*.log"))
	b, _ := os.ReadFile(files[0])
	b[len(b)/2] ^= 0xFF
	os.WriteFile(files[0], b, 0o644)

	out, err := exec.Command(exe, "-addr", "127.0.0.1:0", "-data", dir, "-bots=false").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(string(out), "log is damaged") {
		t.Fatalf("got %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
