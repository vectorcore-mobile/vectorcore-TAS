// Command voicemail runs the voicemail server (docs/voicemail.md).
//
// ref: cmd/tas/main.go (same flags and start-up order).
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
	"vectorcore-tas/internal/logs"
	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/siplog"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/voicemail"
	"vectorcore-tas/roles/voicemail/mailbox"
	web "vectorcore-tas/web/voicemail"
)

var (
	version   = "dev"
	buildDate = "unknown"
)

const title = "VectorCore Voicemail"

func main() {
	path := flag.String("c", "", "configuration file")
	openapi := flag.Bool("openapi", false, "print the API description and exit")
	debug := flag.Bool("d", false, "log to the console as well")
	showVersion := flag.Bool("v", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("voicemail %s (built %s)\n", version, buildDate)
		return
	}
	var err error
	if *openapi {
		err = printOpenAPI()
	} else {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = run(ctx, *path, *debug, nil)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "voicemail:", err)
		os.Exit(1)
	}
}

func printOpenAPI() error {
	_, a := mgmt.New(mgmt.Options{Title: title, Version: "v1", Register: api.Voicemail{}.Register})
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

// run runs the server until ctx ends. started, if not nil, is told the
// addresses in use.
func run(ctx context.Context, path string, debug bool, started func(sip, api string)) error {
	if !debug {
		fmt.Println("Starting " + title)
	}
	settings := config.NewManager(config.ManagerOptions{Path: path, New: func() config.File { return &voicemail.Config{} },
		Locked: []string{"api", "api_listening"}, Restart: voicemail.RestartPaths})
	file, err := settings.Load()
	if err != nil {
		return err
	}
	cfg := *file.(*voicemail.Config)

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

	set, err := cfg.Settings()
	if err != nil {
		return err
	}
	users, pool, err := cfg.NewUsers(log)
	if err != nil {
		return err
	}
	store, err := mailbox.Open(cfg.Voicemail.Directory, log)
	if err != nil {
		return err
	}
	defer store.Close()
	service, err := voicemail.New(set, store, users, log)
	if err != nil {
		return err
	}
	diaCtx, diaStop := context.WithCancel(context.Background())
	diaDone := make(chan struct{})
	if pool != nil {
		go func() { pool.Start(diaCtx); close(diaDone) }()
	} else {
		close(diaDone)
	}
	stopDiameter := func(c context.Context) {
		diaStop()
		select {
		case <-diaDone:
		case <-c.Done():
		}
	}
	timeout := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownTimeout))
	}
	sipServer, err := transport.Listen(cfg.SIP.Addr(), cfg.SIP.Limits(), log)
	if err != nil {
		c, cancel := timeout()
		defer cancel()
		stopDiameter(c)
		return err
	}
	stopAll := func(s *mgmt.Server) {
		c, cancel := timeout()
		defer cancel()
		if s != nil {
			_ = s.Stop(c)
		}
		service.Close(c) // before SIP: the calls say goodbye
		_ = sipServer.Close(c)
		stopDiameter(c)
	}
	wire := &siplog.SIPLog{Log: log, Out: sipServer}
	wire.Trace.Store(*cfg.SIP.Trace)
	timers := cfg.Transactions.Timers()
	layer, err := txn.New(txn.Config{SentBy: sipServer.Addr(), MaxTransactions: cfg.Transactions.Max,
		ServerTimers: func(transport.Source) txn.Timers { return timers }}, wire, service, log)
	if err == nil {
		err = service.Start(cfg.AgentConfig(cfg.Resolver()), layer, wire)
	}
	if err != nil {
		stopAll(nil)
		return err
	}
	wire.Next = layer
	sipServer.Start(wire)

	settings.OnApply(func(f config.File) error {
		c := f.(*voicemail.Config)
		level.Set(c.Log.LevelValue())
		wire.Trace.Store(*c.SIP.Trace)
		return nil
	})
	settings.ReloadOnHUP(ctx)

	role := api.Voicemail{Version: version, BuildDate: buildDate, StartedAt: time.Now(), SIP: sipServer, Service: service,
		Diameter: pool, Listening: cfg.APIListening, Logs: recent, Settings: settings}
	h, _ := mgmt.New(mgmt.Options{Title: title, Version: version, UI: web.Files(), Metrics: role.Metrics, Register: role.Register})
	srv, err := mgmt.Start(cfg.API.Listen, h, cfg.API.Limits(), log)
	if err != nil {
		stopAll(nil)
		return err
	}
	boxes, messages := store.Totals()
	log.Info("voicemail started", "version", version, "sip", sipServer.Addr(), "api", srv.Addr(), "mailboxes", boxes, "messages", messages)
	if started != nil {
		started(sipServer.Addr().String(), srv.Addr())
	}
	<-ctx.Done()
	log.Info("voicemail stopping")
	stopAll(srv)
	return nil
}
