// Command loadtest measures the exchange.
//
// Orders are sent on a fixed timetable, even when the exchange is slow, and
// every delay is counted from the moment the order should have been sent.
// Waiting for slow answers before sending more would hide the worst delays.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"runtime"
	rpprof "runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"stockexchange/internal/app"
	"stockexchange/internal/book"
	"stockexchange/internal/engine"
)

const accounts = 50

// refused counts answers such as "not enough shares" or "already filled".
var refused atomic.Int64

func main() {
	mode := flag.String("mode", "all", "engine (matching only), durable (with saving to disk), http (the full path), all of these, or soak (robots only)")
	rates := flag.String("rates", "", "orders per second to try, separated by commas")
	seconds := flag.Int("seconds", 8, "how long to run each rate")
	serve := flag.String("serve", "", "used by the test itself to start a server")
	profile := flag.String("pprof", "", "in http mode, address for the server's profiler")
	cpu := flag.String("cpuprofile", "", "write a CPU profile of this process, for the engine and durable modes")
	minutes := flag.Float64("minutes", 10, "how long the soak mode runs")
	flag.Parse()
	if *serve != "" {
		check(runServer(*serve, *profile))
		return
	}

	if *cpu != "" {
		f, err := os.Create(*cpu)
		check(err)
		check(rpprof.StartCPUProfile(f))
		defer rpprof.StopCPUProfile()
	}
	fmt.Printf("%s %s/%s, %d CPU threads, %s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), os.Getenv("PROCESSOR_IDENTIFIER"))
	if *mode == "soak" {
		soak(time.Duration(*minutes * float64(time.Minute)))
		return
	}
	fmt.Println("70% limit orders, 10% market orders, 20% cancels, over 3 symbols and 50 accounts")
	length := time.Duration(*seconds) * time.Second
	if *mode == "engine" || *mode == "all" {
		engineOnly()
	}
	if *mode == "durable" || *mode == "all" {
		durable(parseRates(*rates, "5000,20000,40000"), length)
	}
	if *mode == "http" || *mode == "all" {
		overHTTP(parseRates(*rates, "1000,2000,4000,6000"), length, *profile)
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}

func parseRates(text, normal string) (out []int) {
	if text == "" {
		text = normal
	}
	for _, s := range strings.Split(text, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err == nil && n < 1 {
			err = errors.New("rates must be positive")
		}
		check(err)
		out = append(out, n)
	}
	return out
}

// maker produces a realistic mix of commands. Prices stay near 100 rupees, so
// that a good part of the orders trade.
type maker struct {
	rng *rand.Rand
	n   int
	run string
	// The newest order that is still waiting, to cancel now and then.
	open, owner uint64
}

func (m *maker) next() engine.Command {
	m.n++
	acct := uint64(1 + m.rng.IntN(accounts))
	p := m.rng.IntN(10)
	if p < 2 && m.open > 0 {
		c := engine.Command{Kind: engine.CancelOrder, Account: m.owner, OrderID: m.open}
		m.open = 0
		return c
	}
	c := engine.Command{Kind: engine.PlaceOrder, Account: acct, ClientID: m.run + strconv.Itoa(m.n), Symbol: m.rng.IntN(len(engine.Symbols)),
		Side: book.Side(1 + m.rng.IntN(2)), Type: book.Limit, Price: int64(9950 + m.rng.IntN(101)), Qty: int64(1 + m.rng.IntN(20))}
	if p == 2 {
		c.Type, c.Price = book.Market, 0
	}
	return c
}

func openAccount(id uint64) engine.Command {
	return engine.Command{Kind: engine.OpenAccount, Account: id, Cash: 1_000_000_000_00, Shares: []int64{10_000_000, 10_000_000, 10_000_000}}
}

func report(name string, took time.Duration, delays []time.Duration) {
	slices.Sort(delays)
	at := func(p float64) string {
		d := delays[min(len(delays)-1, int(p*float64(len(delays))))]
		if d < time.Millisecond {
			return fmt.Sprintf("%.1fµs", float64(d)/1e3)
		}
		return fmt.Sprintf("%.1fms", float64(d)/1e6)
	}
	fmt.Printf("%-26s %10.0f %10s %10s %10s %10s\n", name, float64(len(delays))/took.Seconds(), at(.5), at(.95), at(.99), at(1))
}

func header(title string) {
	fmt.Printf("\n%s\n%-26s %10s %10s %10s %10s %10s\n", title, "", "orders/s", "p50", "p95", "p99", "max")
}

// engineOnly times matching and money on one goroutine, with no queue, disk
// or network.
func engineOnly() {
	header("Engine alone, nothing is saved")
	s := engine.NewState()
	for id := uint64(1); id <= accounts; id++ {
		s.Apply(s.Seq()+1, 0, openAccount(id))
	}
	m := &maker{rng: rand.New(rand.NewPCG(1, 1))}
	const n = 1_000_000
	delays := make([]time.Duration, 0, n)
	var recent []engine.Order
	var busy time.Duration
	for range n {
		c := m.next()
		if len(recent) > 1000 && m.rng.IntN(5) == 0 {
			o := recent[m.rng.IntN(len(recent))]
			c = engine.Command{Kind: engine.CancelOrder, Account: o.Account, OrderID: o.ID}
		}
		at := precise()
		r, _ := s.Apply(s.Seq()+1, 0, c)
		d := at.since()
		busy += d
		delays = append(delays, d)
		if r.Order.Status == engine.Open {
			if len(recent) < 5000 {
				recent = append(recent, r.Order)
			} else {
				recent[m.rng.IntN(len(recent))] = r.Order
			}
		}
	}
	check(s.Check())
	report("one at a time", busy, delays)
}

// openLoop calls send on a fixed timetable and measures from the planned time.
func openLoop(rate int, length time.Duration, workers int, send func(worker int) error) (time.Duration, []time.Duration, int64, error) {
	total := int(float64(rate) * length.Seconds())
	refused.Store(0)
	planned := make(chan time.Time, total) // big enough to never hold up the timetable
	delays := make([][]time.Duration, workers)
	var failed atomic.Int64
	var firstErr atomic.Value
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for at := range planned {
				if err := send(w); err != nil {
					failed.Add(1)
					firstErr.CompareAndSwap(nil, fmt.Errorf("%w", err))
					continue
				}
				delays[w] = append(delays[w], time.Since(at))
			}
		})
	}
	began := time.Now()
	gap := time.Second / time.Duration(rate)
	for i := range total {
		at := began.Add(time.Duration(i) * gap)
		if wait := time.Until(at); wait > 0 {
			time.Sleep(wait)
		}
		planned <- at
	}
	close(planned)
	wg.Wait()
	took := time.Since(began)
	var all []time.Duration
	for _, d := range delays {
		all = append(all, d...)
	}
	err, _ := firstErr.Load().(error)
	return took, all, failed.Load(), err
}

func result(rate int, took time.Duration, delays []time.Duration, failed int64, err error) {
	if len(delays) == 0 {
		check(fmt.Errorf("every order failed: %w", err))
	}
	name := fmt.Sprintf("asked for %d/s", rate)
	report(name, took, delays)
	fmt.Printf("  %.1f%% were answered with a refusal, for example because the order to cancel had just been filled\n", 100*float64(refused.Load())/float64(len(delays)))
	if failed > 0 {
		fmt.Printf("  %d orders got no proper answer, first reason: %v\n", failed, err)
	}
	if float64(len(delays))/took.Seconds() < 0.97*float64(rate) {
		fmt.Println("  could not keep up with this rate")
	}
}

func durable(rates []int, length time.Duration) {
	header("Engine with saving to disk, no network")
	for _, rate := range rates {
		func() {
			dir, err := os.MkdirTemp("", "exchange-load-")
			check(err)
			defer os.RemoveAll(dir)
			store, state, _, err := engine.OpenStore(engine.StoreOptions{Dir: dir})
			check(err)
			e := engine.Start(engine.Config{State: state, Log: store, SaveSnapshot: store.SaveSnapshot, SnapshotEvery: 50_000, QueueSize: 1 << 16})
			ctx := context.Background()
			for id := uint64(1); id <= accounts; id++ {
				_, err := e.Submit(ctx, openAccount(id))
				check(err)
			}
			const workers = 2000
			makers := make([]*maker, workers)
			for i := range makers {
				makers[i] = &maker{rng: rand.New(rand.NewPCG(uint64(i), 1)), run: strconv.Itoa(i) + "-"}
			}
			took, delays, failed, err := openLoop(rate, length, workers, func(w int) error {
				r, err := e.Submit(ctx, makers[w].next())
				if r.Order.Status == engine.Open {
					makers[w].open, makers[w].owner = r.Order.ID, r.Order.Account
				}
				if r.Reject != engine.Accepted {
					refused.Add(1)
				}
				return err
			})
			result(rate, took, delays, failed, err)
			fmt.Printf("  %.1f commands per disk sync\n", float64(e.Seq())/float64(max(1, e.Batches())))
			e.Close()
			store.Close()
		}()
	}
}

func runServer(dir, profile string) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	a, err := app.Start(app.Config{Dir: dir, NoLimits: true, Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))})
	if err != nil {
		return err
	}
	if profile != "" {
		go http.ListenAndServe(profile, profiler())
	}
	fmt.Println(l.Addr())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { io.Copy(io.Discard, os.Stdin); cancel() }() // stop when the test closes our input
	return a.Serve(ctx, l)
}

func overHTTP(rates []int, length time.Duration, profile string) {
	header("Full path over HTTP, saved to disk before every answer")
	for _, rate := range rates {
		func() {
			dir, err := os.MkdirTemp("", "exchange-load-")
			check(err)
			defer os.RemoveAll(dir)
			self, err := os.Executable()
			check(err)
			cmd := exec.Command(self, "-serve", dir, "-pprof", profile)
			cmd.Stderr = os.Stderr
			in, err := cmd.StdinPipe()
			check(err)
			out, err := cmd.StdoutPipe()
			check(err)
			check(cmd.Start())
			defer func() { in.Close(); cmd.Wait() }()
			line := make([]byte, 100)
			n, err := out.Read(line)
			check(err)
			url := "http://" + strings.TrimSpace(string(line[:n]))

			people := make([]*http.Client, accounts)
			transport := &http.Transport{MaxIdleConns: 1000, MaxIdleConnsPerHost: 1000}
			for i := range people {
				jar, _ := cookiejar.New(nil)
				people[i] = &http.Client{Jar: jar, Transport: transport, Timeout: 30 * time.Second}
				_, err := post(people[i], url+"/api/signup", map[string]string{"username": fmt.Sprint("load", i), "password": "password123"})
				check(err)
			}
			const workers = 256
			// Connect everyone first, as opening a connection is not part of an order.
			var ready sync.WaitGroup
			for w := range workers {
				ready.Go(func() {
					time.Sleep(time.Duration(w) * 2 * time.Millisecond)
					res, err := people[w%accounts].Get(url + "/api/me")
					check(err)
					// Not reading the answer yet keeps the connection busy, so that
					// the next worker has to open its own.
					time.Sleep(700 * time.Millisecond)
					io.Copy(io.Discard, res.Body)
					res.Body.Close()
				})
			}
			ready.Wait()
			makers := make([]*maker, workers)
			for i := range makers {
				makers[i] = &maker{rng: rand.New(rand.NewPCG(uint64(i), 1)), run: strconv.Itoa(i) + "-"}
			}
			took, delays, failed, err := openLoop(rate, length, workers, func(w int) error {
				c := makers[w].next()
				person := people[w%accounts]
				if c.Kind == engine.CancelOrder {
					req, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/api/orders/%d", url, c.OrderID), nil)
					_, err := do(person, req)
					return err
				}
				// These accounts are ordinary ones, so quantities are small.
				id, err := post(person, url+"/api/orders", map[string]any{"clientOrderId": c.ClientID, "symbol": engine.Symbols[c.Symbol].Name,
					"side": c.Side.String(), "type": c.Type.String(), "price": c.Price, "qty": 1 + c.Qty/10})
				if id > 0 {
					makers[w].open = id
				}
				return err
			})
			result(rate, took, delays, failed, err)
		}()
	}
}

func post(c *http.Client, url string, body any) (uint64, error) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	return do(c, req)
}

// do treats answers such as "not enough shares" or "already filled" as fine:
// they went through the whole path and were saved like any other command.
func do(c *http.Client, req *http.Request) (uint64, error) {
	res, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, err
	}
	switch res.StatusCode {
	case 200, 201:
	case 404, 422:
		refused.Add(1)
	default:
		return 0, fmt.Errorf("status %d: %s", res.StatusCode, b)
	}
	var r struct {
		Order struct {
			ID     uint64
			Status string
		}
	}
	json.Unmarshal(b, &r)
	if r.Order.Status != "open" {
		return 0, nil
	}
	return r.Order.ID, nil
}
