// Command tas runs the telephony application server.
//
// ref: vectorcore-IMS cmd/scscf/main.go (same flags and start-up order).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"vectorcore-tas/api"
	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/logs"
	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/siplog"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas"
	"vectorcore-tas/roles/tas/store"
	"vectorcore-tas/web"
)

var (
	version   = "dev"
	buildDate = "unknown"
)

func main() {
	path := flag.String("c", "", "configuration file")
	openapi := flag.Bool("openapi", false, "print the API description and exit")
	debug := flag.Bool("d", false, "log to the console as well")
	showVersion := flag.Bool("v", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("tas %s (built %s)\n", version, buildDate)
		return
	}
	var err error
	if *openapi {
		err = printOpenAPI()
	} else {
		err = run(*path, *debug)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tas:", err)
		os.Exit(1)
	}
}

func printOpenAPI() error {
	_, a := mgmt.New(mgmt.Options{Title: "VectorCore TAS", Version: "v1", Register: api.TAS{}.Register})
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(a.OpenAPI())
}

// openLog opens the log file for appending, and makes its directory if needed.
func openLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("log.file: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return nil, fmt.Errorf("log.file: %w", err)
	}
	return f, nil
}

func run(path string, debug bool) error {
	if !debug {
		fmt.Println("Starting VectorCore TAS")
	}
	settings := config.NewManager(config.ManagerOptions{Path: path, New: func() config.File { return &tas.Config{} },
		Locked: []string{"api"}, Restart: tas.RestartPaths})
	file, err := settings.Load()
	if err != nil {
		return err
	}
	cfg := *file.(*tas.Config)

	level := new(slog.LevelVar)
	level.Set(cfg.Log.LevelValue())
	recent := logs.NewRing(cfg.Log.Recent)
	handlers := []slog.Handler{recent.Handler(level)}
	if debug {
		handlers = append(handlers, slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	}
	if *cfg.Log.File != "" {
		f, err := openLog(*cfg.Log.File)
		if err != nil {
			return err
		}
		defer f.Close()
		handlers = append(handlers, slog.NewJSONHandler(f, &slog.HandlerOptions{Level: level}))
	}
	log := slog.New(slog.NewMultiHandler(handlers...))
	settings.SetLog(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	set, err := cfg.Settings()
	if err != nil {
		return err
	}
	core := tas.New(set, cfg.Resolver(), log)
	// The users' settings are in the HSS (Sh) when the MMTel module is on.
	var pool *diameter.Pool
	if set.MMTel != nil {
		var st *store.Store
		if st, pool, err = cfg.NewSh(set.MMTel, log); err != nil {
			return err
		}
		core.UseStore(st)
	}
	diaCtx, diaStop := context.WithCancel(context.Background())
	defer diaStop()
	diaDone := make(chan struct{})
	if pool != nil {
		go func() { pool.Start(diaCtx); close(diaDone) }()
	} else {
		close(diaDone)
	}
	pc, err := proxy.New(cfg.ProxyConfig(), core, log)
	if err != nil {
		return err
	}
	sipServer, err := transport.Listen(cfg.SIP.Addr(), cfg.SIP.Limits(), log)
	if err != nil {
		return err
	}
	wire := &siplog.SIPLog{Log: log, Out: sipServer}
	wire.Trace.Store(*cfg.SIP.Trace)
	timers := cfg.Transactions.Timers()
	layer, err := txn.New(txn.Config{SentBy: sipServer.Addr(), MaxTransactions: cfg.Transactions.Max,
		ServerTimers: func(transport.Source) txn.Timers { return timers }}, wire, pc, log)
	if err != nil {
		c, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownTimeout))
		defer cancel()
		_ = sipServer.Close(c)
		return err
	}
	pc.Attach(layer, wire)
	core.Attach(layer, wire)
	wire.Next = layer
	sipServer.Start(wire)

	settings.OnApply(func(f config.File) error {
		c := f.(*tas.Config)
		if err := core.ApplyConfig(c); err != nil {
			return err
		}
		level.Set(c.Log.LevelValue())
		wire.Trace.Store(*c.SIP.Trace)
		return nil
	})
	settings.ReloadOnHUP(ctx)

	stopAll := func(s *mgmt.Server) {
		c, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownTimeout))
		defer cancel()
		if s != nil {
			_ = s.Stop(c)
		}
		_ = sipServer.Close(c)
		diaStop()
		select {
		case <-diaDone:
		case <-c.Done():
		}
	}
	role := api.TAS{Version: version, BuildDate: buildDate, StartedAt: time.Now(), SIP: sipServer, Core: core,
		Diameter: pool, Logs: recent, Settings: settings}
	h, _ := mgmt.New(mgmt.Options{Title: "VectorCore TAS", Version: version, UI: web.Files(), Metrics: role.Metrics, Register: role.Register})
	srv, err := mgmt.Start(cfg.API.Listen, h, cfg.API.Limits(), log)
	if err != nil {
		stopAll(nil)
		return err
	}
	log.Info("tas started", "version", version, "sip", sipServer.Addr(), "api", srv.Addr())
	<-ctx.Done()
	log.Info("tas stopping")
	stopAll(srv)
	return nil
}
