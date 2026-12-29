// Package history keeps past trades, finished orders, candles and users in
// SQLite.
//
// The log is the source of truth. This database may be behind it after a
// crash, so it stores the number of the last command it has seen in the same
// transaction as the data, and catches up from there.
package history

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure Go driver, so no C compiler is needed

	"stockexchange/internal/engine"
)

const schema = `
CREATE TABLE IF NOT EXISTS progress (one INTEGER PRIMARY KEY CHECK (one = 1), seq INTEGER NOT NULL);
INSERT OR IGNORE INTO progress VALUES (1, 0);
CREATE TABLE IF NOT EXISTS trades (
	id INTEGER PRIMARY KEY, symbol INTEGER NOT NULL, price INTEGER NOT NULL, qty INTEGER NOT NULL,
	taker_side INTEGER NOT NULL, buy_order INTEGER NOT NULL, sell_order INTEGER NOT NULL,
	buyer INTEGER NOT NULL, seller INTEGER NOT NULL, time INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS trades_symbol ON trades (symbol, id);
CREATE INDEX IF NOT EXISTS trades_buyer ON trades (buyer, id);
CREATE INDEX IF NOT EXISTS trades_seller ON trades (seller, id);
CREATE TABLE IF NOT EXISTS orders (
	id INTEGER PRIMARY KEY, account INTEGER NOT NULL, client_id TEXT NOT NULL, symbol INTEGER NOT NULL,
	side INTEGER NOT NULL, type INTEGER NOT NULL, price INTEGER NOT NULL, qty INTEGER NOT NULL,
	filled INTEGER NOT NULL, cancelled INTEGER NOT NULL, cost INTEGER NOT NULL, status INTEGER NOT NULL,
	reason INTEGER NOT NULL, reject INTEGER NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS orders_account ON orders (account, id);
CREATE TABLE IF NOT EXISTS candles (
	symbol INTEGER NOT NULL, interval INTEGER NOT NULL, start INTEGER NOT NULL,
	open INTEGER NOT NULL, high INTEGER NOT NULL, low INTEGER NOT NULL, close INTEGER NOT NULL, volume INTEGER NOT NULL,
	PRIMARY KEY (symbol, interval, start)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE, password TEXT NOT NULL,
	account INTEGER NOT NULL UNIQUE, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash BLOB PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users (id), expires INTEGER NOT NULL) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS sessions_expires ON sessions (expires);
`

// Intervals are the candle lengths, in milliseconds.
var Intervals = map[string]int64{"10s": 10_000, "1m": 60_000, "5m": 300_000, "1h": 3_600_000}

// DB is the database. It is safe for use by many goroutines.
type DB struct {
	write *sql.DB // one connection, because SQLite allows one writer
	read  *sql.DB
	seq   atomic.Uint64
	log   *slog.Logger
	dir   string

	mu      sync.Mutex
	backlog []engine.Update
	wake    chan struct{}
	stop    chan struct{}
	stopped chan struct{}
	started atomic.Bool
	waiting atomic.Int64
}

func connect(path string, conns int) (*sql.DB, error) {
	// FULL makes SQLite sync on every commit, so a sign up is never lost.
	q := url.Values{"_pragma": {"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(1)", "cache_size(-4000)"}}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	return db, nil
}

// Open opens or creates the database.
func Open(path string, log *slog.Logger) (*DB, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	w, err := connect(path, 1)
	if err != nil {
		return nil, err
	}
	d := &DB{write: w, log: log, dir: filepath.Dir(path), wake: make(chan struct{}, 1), stop: make(chan struct{}), stopped: make(chan struct{})}
	if _, err := w.Exec(schema); err != nil {
		w.Close()
		return nil, fmt.Errorf("opening history: %w", err)
	}
	var seq uint64
	if err := w.QueryRow(`SELECT seq FROM progress`).Scan(&seq); err != nil {
		w.Close()
		return nil, err
	}
	d.seq.Store(seq)
	if d.read, err = connect(path, 4); err != nil {
		w.Close()
		return nil, err
	}
	return d, nil
}

// Dir is the folder that holds the database.
func (d *DB) Dir() string { return d.dir }

// Seq is the last command whose changes are safely stored here.
func (d *DB) Seq() uint64 { return d.seq.Load() }

type candleKey struct {
	symbol          int
	interval, start int64
}

type candle struct{ open, high, low, close, volume int64 }

// Write stores updates in one transaction. They must follow on from Seq.
func (d *DB) Write(updates []engine.Update) error {
	if len(updates) == 0 {
		return nil
	}
	if updates[0].Seq != d.Seq()+1 {
		return fmt.Errorf("history is at %d and cannot store %d next", d.Seq(), updates[0].Seq)
	}
	tx, err := d.write.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	insTrade, err := tx.Prepare(`INSERT INTO trades VALUES (?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	insOrder, err := tx.Prepare(`INSERT INTO orders VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	candles := map[candleKey]*candle{}
	for _, u := range updates {
		for _, t := range u.Trades {
			if _, err := insTrade.Exec(t.ID, t.Symbol, t.Price, t.Qty, t.TakerSide, t.BuyOrder, t.SellOrder, t.Buyer, t.Seller, t.Time); err != nil {
				return err
			}
			for _, interval := range Intervals {
				k := candleKey{t.Symbol, interval, t.Time - t.Time%interval}
				c, ok := candles[k]
				if !ok {
					candles[k] = &candle{t.Price, t.Price, t.Price, t.Price, t.Qty}
					continue
				}
				c.high, c.low, c.close = max(c.high, t.Price), min(c.low, t.Price), t.Price
				c.volume += t.Qty
			}
		}
		for _, o := range u.Orders {
			if o.Status == engine.Open {
				continue // open orders live in the engine
			}
			if _, err := insOrder.Exec(o.ID, o.Account, o.ClientID, o.Symbol, o.Side, o.Type, o.Price, o.Qty, o.Filled,
				o.Cancelled, o.Cost, o.Status, o.Reason, o.Reject, o.CreatedAt, o.UpdatedAt); err != nil {
				return err
			}
		}
	}
	for k, c := range candles {
		if _, err := tx.Exec(`INSERT INTO candles VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT DO UPDATE SET high = max(high, excluded.high), low = min(low, excluded.low),
			close = excluded.close, volume = volume + excluded.volume`,
			k.symbol, k.interval, k.start, c.open, c.high, c.low, c.close, c.volume); err != nil {
			return err
		}
	}
	last := updates[len(updates)-1].Seq
	if _, err := tx.Exec(`UPDATE progress SET seq = ?`, last); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.seq.Store(last)
	return nil
}

// Start begins storing what Enqueue receives, in the background.
func (d *DB) Start() {
	d.started.Store(true)
	go d.run()
}

// Enqueue hands over updates without waiting for the disk.
func (d *DB) Enqueue(updates []engine.Update) {
	d.mu.Lock()
	d.backlog = append(d.backlog, updates...)
	d.mu.Unlock()
	d.waiting.Add(int64(len(updates)))
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Backlog is how many updates are not stored yet.
func (d *DB) Backlog() int { return int(d.waiting.Load()) }

const maxWrite = 5000 // updates in one transaction

func (d *DB) run() {
	defer close(d.stopped)
	for {
		select {
		case <-d.wake:
			d.drain()
			select { // let small batches gather, to sync less often
			case <-time.After(50 * time.Millisecond):
			case <-d.stop:
			}
		case <-d.stop:
			d.drain()
			return
		}
	}
}

func (d *DB) drain() {
	for {
		d.mu.Lock()
		all := d.backlog
		d.backlog = nil
		d.mu.Unlock()
		if len(all) == 0 {
			return
		}
		for len(all) > 0 {
			n := min(len(all), maxWrite)
			for {
				err := d.Write(all[:n])
				if err == nil {
					break
				}
				d.log.Error("saving history failed, will try again", "error", err)
				select {
				case <-time.After(time.Second):
				case <-d.stop:
					return // the log still has everything
				}
			}
			d.waiting.Add(-int64(n))
			all = all[n:]
		}
	}
}

// Close stores what is waiting and closes the database.
func (d *DB) Close() error {
	if d.started.Load() {
		close(d.stop)
		<-d.stopped
	}
	d.read.Close()
	return d.write.Close()
}

// Trades returns the newest trades of a symbol, newest first.
func (d *DB) Trades(ctx context.Context, symbol, limit int) ([]engine.Trade, error) {
	return d.trades(ctx, `SELECT id, symbol, price, qty, taker_side, buy_order, sell_order, buyer, seller, time
		FROM trades WHERE symbol = ? ORDER BY id DESC LIMIT ?`, symbol, limit)
}

// AccountTrades returns an account's newest trades before an ID, newest first.
func (d *DB) AccountTrades(ctx context.Context, account, before uint64, limit int) ([]engine.Trade, error) {
	return d.trades(ctx, `SELECT * FROM (SELECT * FROM (SELECT id, symbol, price, qty, taker_side, buy_order, sell_order, buyer, seller, time
			FROM trades WHERE buyer = ?1 AND id < ?2 ORDER BY id DESC LIMIT ?3)
		UNION ALL SELECT * FROM (SELECT id, symbol, price, qty, taker_side, buy_order, sell_order, buyer, seller, time
			FROM trades WHERE seller = ?1 AND id < ?2 ORDER BY id DESC LIMIT ?3)) ORDER BY id DESC LIMIT ?3`, account, before, limit)
}

func (d *DB) trades(ctx context.Context, query string, args ...any) ([]engine.Trade, error) {
	rows, err := d.read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []engine.Trade{}
	for rows.Next() {
		var t engine.Trade
		if err := rows.Scan(&t.ID, &t.Symbol, &t.Price, &t.Qty, &t.TakerSide, &t.BuyOrder, &t.SellOrder, &t.Buyer, &t.Seller, &t.Time); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Orders returns an account's finished orders before an ID, newest first.
func (d *DB) Orders(ctx context.Context, account, before uint64, limit int) ([]engine.Order, error) {
	rows, err := d.read.QueryContext(ctx, `SELECT id, account, client_id, symbol, side, type, price, qty, filled, cancelled,
		cost, status, reason, reject, created, updated FROM orders WHERE account = ? AND id < ? ORDER BY id DESC LIMIT ?`, account, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []engine.Order{}
	for rows.Next() {
		var o engine.Order
		if err := rows.Scan(&o.ID, &o.Account, &o.ClientID, &o.Symbol, &o.Side, &o.Type, &o.Price, &o.Qty, &o.Filled, &o.Cancelled,
			&o.Cost, &o.Status, &o.Reason, &o.Reject, &o.CreatedAt, &o.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Candle is one bar on the chart. Start is in milliseconds.
type Candle struct {
	Start  int64 `json:"start"`
	Open   int64 `json:"open"`
	High   int64 `json:"high"`
	Low    int64 `json:"low"`
	Close  int64 `json:"close"`
	Volume int64 `json:"volume"`
}

// Candles returns the newest candles, oldest first, and the ID of the last
// trade they include, so that a viewer knows which live trades to add.
func (d *DB) Candles(ctx context.Context, symbol int, interval int64, limit int) ([]Candle, uint64, error) {
	// One transaction, so that both answers are from the same moment.
	tx, err := d.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var last uint64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM trades WHERE symbol = ?`, symbol).Scan(&last); err != nil {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT start, open, high, low, close, volume FROM
		(SELECT * FROM candles WHERE symbol = ? AND interval = ? ORDER BY start DESC LIMIT ?) ORDER BY start`, symbol, interval, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Candle{}
	for rows.Next() {
		var c Candle
		if err := rows.Scan(&c.Start, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, last, rows.Err()
}

// SkipTo moves an empty database forward without storing anything. It is used
// when the database was deleted and the log no longer goes back to the start.
func (d *DB) SkipTo(seq uint64) error {
	if d.Seq() != 0 {
		return fmt.Errorf("history has a gap between %d and %d", d.Seq(), seq)
	}
	if _, err := d.write.Exec(`UPDATE progress SET seq = ?`, seq); err != nil {
		return err
	}
	d.seq.Store(seq)
	return nil
}
