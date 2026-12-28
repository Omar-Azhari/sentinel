// Command api serves Sentinel's HTTP API, SSE stream and public status payload.
package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"
	_ "time/tzdata" // display time zones without relying on the host's zoneinfo

	"sentinel/internal/api"
	"sentinel/internal/app"
	"sentinel/internal/config"
	"sentinel/internal/events"
	"sentinel/internal/netguard"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/logx"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/platform/secretbox"
	"sentinel/internal/queue"
	"sentinel/internal/service"
	"sentinel/internal/store"
)

func main() {
	// All times are handled and emitted in UTC regardless of the host zone.
	time.Local = time.UTC
	cfg, err := config.Load()
	if err != nil {
		logx.New("api", "info").Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	log := logx.New("api", cfg.LogLevel)
	if err := run(cfg, log); err != nil {
		log.Error("api stopped with error", "err", err)
		os.Exit(1)
	}
}

func run(cfg *config.Config, l *slog.Logger) error {
	ctx, stop := app.SignalContext()
	defer stop()

	pool, err := app.OpenPostgres(ctx, l, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if os.Getenv("AUTO_MIGRATE") != "false" {
		applied, err := db.Migrate(ctx, pool)
		if err != nil {
			return err
		}
		if len(applied) > 0 {
			l.Info("migrations applied", "versions", applied)
		}
	}
	rdb, err := app.OpenRedis(ctx, l, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer rdb.Close()

	box, err := secretbox.New(cfg.SecretsKey)
	if err != nil {
		return err
	}
	reg := metrics.NewRegistry()
	st := store.New(pool)
	q := queue.New(rdb)
	hub := events.NewHub(l)
	go hub.Run(ctx, rdb)
	pub := &events.RedisPublisher{RDB: rdb, Log: l}
	policy := netguard.NewPolicy(cfg.DevTargetAllowlist)
	deps := &service.Deps{Pool: pool, Store: st, Box: box, Policy: policy, Queue: q, Pub: pub, AppURL: cfg.PublicURL,
		MinInterval: cfg.MinIntervalSeconds, MaxMonitors: cfg.MaxMonitorsPerWorkspace, Regions: cfg.Regions, LiveNotify: cfg.NotifyLiveDelivery}
	srv := api.New(cfg, pool, rdb, st, q, hub, l, reg, deps)

	// Request contexts derive from baseCtx so open SSE streams end on shutdown.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}
	httpSrv.RegisterOnShutdown(cancelBase)

	internal := app.InternalServer(cfg.InternalAddr, cfg.MetricsToken, reg, func(ctx context.Context) error { return pool.Ping(ctx) })
	go func() { _ = app.Serve(ctx, l, internal, 5*time.Second) }()

	l.Info("api starting", "env", cfg.Env, "demo_mode", cfg.DemoMode, "regions", cfg.Regions,
		"dev_allowlist", len(cfg.DevTargetAllowlist) > 0, "live_notifications", cfg.NotifyLiveDelivery)
	return app.Serve(ctx, l, httpSrv, 20*time.Second)
}
