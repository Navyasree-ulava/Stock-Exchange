// Command exchange runs the stock exchange server.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"

	"stockexchange/internal/app"
	"stockexchange/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "exchange:", err)
		os.Exit(1)
	}
}

func run() error {
	addr := flag.String("addr", "127.0.0.1:8080", "address to listen on")
	dir := flag.String("data", "data", "folder for the log, snapshots and history")
	bots := flag.Bool("bots", true, "run the simulated traders")
	pace := flag.Duration("bot-pace", 600*time.Millisecond, "average time between one robot's actions")
	secure := flag.Bool("secure-cookies", false, "only send login cookies over HTTPS, use this behind an HTTPS proxy")
	noLimits := flag.Bool("no-limits", false, "turn off rate limits, for load tests only")
	keepLog := flag.Bool("keep-log", false, "never delete old log files")
	every := flag.Uint64("snapshot-every", 50_000, "commands between snapshots")
	profile := flag.String("pprof", "", "address for the Go profiler, for example 127.0.0.1:6060")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	if ip := l.Addr().(*net.TCPAddr).IP; !ip.IsLoopback() && !*secure {
		log.Warn("other computers can connect, but cookies are not limited to HTTPS")
	}
	if *noLimits {
		log.Warn("rate limits are off")
	}
	if *profile != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		go func() { log.Error("profiler stopped", "error", http.ListenAndServe(*profile, mux)) }()
	}
	a, err := app.Start(app.Config{Dir: *dir, Web: web.Files(), Log: log, Bots: *bots, BotPace: *pace, KeepLog: *keepLog,
		SnapshotEvery: *every, SecureCookies: *secure, NoLimits: *noLimits})
	if err != nil {
		l.Close()
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Info("exchange is open", "url", "http://"+l.Addr().String())
	if err := a.Serve(ctx, l); err != nil {
		return err
	}
	log.Info("exchange closed cleanly")
	return nil
}
