// Package app joins all the parts into a running exchange.
package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"stockexchange/internal/api"
	"stockexchange/internal/bots"
	"stockexchange/internal/engine"
	"stockexchange/internal/feed"
	"stockexchange/internal/history"
)

// maxBacklog is how far history may fall behind before new orders are refused.
const maxBacklog = 100_000

// Config sets up the exchange.
type Config struct {
	Dir           string
	Web           fs.FS
	Log           *slog.Logger
	Bots          bool
	BotPace       time.Duration
	KeepLog       bool
	SnapshotEvery uint64
	SecureCookies bool
	NoLimits      bool
}

// App is a running exchange.
type App struct {
	Engine   *engine.Engine
	History  *history.DB
	Hub      *feed.Hub
	Handler  http.Handler
	Recovery engine.Recovery

	log      *slog.Logger
	store    *engine.Store
	stopBots context.CancelFunc
	bots     sync.WaitGroup
}

// Start recovers from disk and starts everything except the web server.
func Start(cfg Config) (*App, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.SnapshotEvery == 0 {
		cfg.SnapshotEvery = 50_000
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, err
	}
	db, err := history.Open(filepath.Join(cfg.Dir, "history.db"), cfg.Log)
	if err != nil {
		return nil, err
	}

	// During recovery, history is written directly, in large transactions.
	var pending []engine.Update
	began := time.Now()
	store, state, rec, err := engine.OpenStore(engine.StoreOptions{
		Dir: cfg.Dir, KeepLog: cfg.KeepLog, HistorySeq: db.Seq, Logger: cfg.Log,
		CatchUp: func(u engine.Update) error {
			if len(pending) == 0 && u.Seq != db.Seq()+1 {
				// Only when history was deleted and the old log is gone.
				if err := db.SkipTo(u.Seq - 1); err != nil {
					return err
				}
			}
			if pending = append(pending, u); len(pending) < 5000 {
				return nil
			}
			err := db.Write(pending)
			pending = pending[:0]
			return err
		},
	})
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if err := db.Write(pending); err != nil {
		return nil, errors.Join(err, store.Close(), db.Close())
	}
	if rec.TornBytes > 0 {
		cfg.Log.Warn("removed an unfinished record from the end of the log", "bytes", rec.TornBytes)
	}
	cfg.Log.Info("recovered", "commands", state.Seq(), "accounts", state.Accounts(), "from_snapshot", rec.SnapshotSeq,
		"replayed", rec.Replayed, "history_caught_up", rec.CaughtUp, "took", time.Since(began).Round(time.Millisecond))

	db.Start()
	hub := feed.NewHub(cfg.Log)
	eng := engine.Start(engine.Config{
		State: state, Log: store,
		Publish:      func(u []engine.Update) { db.Enqueue(u); hub.Publish(u) },
		Overloaded:   func() bool { return db.Backlog() > maxBacklog },
		SaveSnapshot: store.SaveSnapshot, SnapshotEvery: cfg.SnapshotEvery,
	})
	go hub.Run(eng)

	a := &App{Engine: eng, History: db, Hub: hub, Recovery: rec, log: cfg.Log, store: store}
	a.Handler = api.New(api.Config{Engine: eng, History: db, Hub: hub, Web: cfg.Web, Log: cfg.Log,
		SecureCookies: cfg.SecureCookies, NoLimits: cfg.NoLimits})
	ctx, cancel := context.WithCancel(context.Background())
	a.stopBots = cancel
	if cfg.Bots {
		a.bots.Go(func() { bots.Run(ctx, eng, bots.Options{Pace: cfg.BotPace, Log: cfg.Log}) })
	}
	return a, nil
}

// Serve answers requests until ctx ends, then shuts everything down in order.
func (a *App) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{
		Handler: a.Handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: slog.NewLogLogger(a.log.Handler(), slog.LevelDebug),
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(l) }()
	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(wait)
	}
	return errors.Join(err, a.Close())
}

// Close finishes accepted orders and saves everything.
func (a *App) Close() error {
	a.stopBots()
	a.bots.Wait()
	a.Hub.Stop()
	a.Engine.Close()
	return errors.Join(a.History.Close(), a.store.Close())
}
