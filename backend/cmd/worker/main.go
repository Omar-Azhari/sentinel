// Command worker runs the background side of Sentinel in one process:
//
//   - scheduler: creates due runs in Postgres and dispatches them to Redis
//     Streams (safe to run in several replicas; claims use SKIP LOCKED)
//   - reconciler: re-dispatches lost messages, expires leases, abandons stale runs
//   - check workers: one consumer per configured region label
//   - notifier: delivers the notification outbox with retries
//   - retention: hourly rollups and bounded deletion of raw results
//
// Each part can be disabled with an environment flag so they can be split
// into separate deployments later.
package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"sentinel/internal/app"
	"sentinel/internal/checker"
	"sentinel/internal/config"
	"sentinel/internal/engine"
	"sentinel/internal/events"
	"sentinel/internal/netguard"
	"sentinel/internal/notify"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/logx"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/platform/secretbox"
	"sentinel/internal/queue"
	"sentinel/internal/retention"
	"sentinel/internal/scheduler"
	"sentinel/internal/worker"
)

func main() {
	// All times are handled and emitted in UTC regardless of the host zone.
	time.Local = time.UTC
	cfg, err := config.Load()
	if err != nil {
		logx.New("worker", "info").Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	log := logx.New("worker", cfg.LogLevel)
	if err := run(cfg, log); err != nil {
		log.Error("worker stopped with error", "err", err)
		os.Exit(1)
	}
}

func run(cfg *config.Config, log *slog.Logger) error {
	ctx, stop := app.SignalContext()
	defer stop()

	pool, err := app.OpenPostgres(ctx, log, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if _, err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	rdb, err := app.OpenRedis(ctx, log, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer rdb.Close()
	box, err := secretbox.New(cfg.SecretsKey)
	if err != nil {
		return err
	}

	reg := metrics.NewRegistry()
	q := queue.New(rdb)
	pub := &events.RedisPublisher{RDB: rdb, Log: log}
	policy := netguard.NewPolicy(cfg.DevTargetAllowlist)
	eng := &engine.Engine{Pool: pool, Pub: pub, AppURL: cfg.PublicURL}
	chk := checker.New(policy)

	var wg sync.WaitGroup
	start := func(name string, fn func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(ctx)
			log.Info("component stopped", "component", name)
		}()
	}

	var sched *scheduler.Scheduler
	if cfg.SchedulerEnabled {
		sched = scheduler.New(pool, q, log.With("component", "scheduler"), reg, cfg.MaxBacklog)
		start("scheduler", sched.Run)
	}

	regions := strings.Split(cfg.WorkerRegion, ",")
	for _, region := range regions {
		region = strings.TrimSpace(region)
		if region == "" {
			continue
		}
		id := cfg.WorkerID + "-" + region
		w := worker.New(id, region, cfg.WorkerConcurrency, cfg.LeaseGrace, pool, q, eng, chk, box, log, reg)
		if sched != nil {
			s := sched
			w.SchedulerInfo = func() (time.Time, time.Duration) { return s.LastTick, s.LastLag }
		}
		start("worker:"+region, func(ctx context.Context) {
			if err := w.Run(ctx); err != nil && ctx.Err() == nil {
				log.Error("worker exited", "region", region, "err", err)
				stop()
			}
		})
	}

	if cfg.NotifierEnabled {
		n := notify.NewNotifier(pool, box, log.With("component", "notifier"), pub, reg, cfg.NotifyLiveDelivery, policy,
			cfg.SMTPAddr, cfg.SMTPFrom, cfg.WebhookSigningKey)
		start("notifier", n.Run)
	}
	if cfg.RetentionEnabled {
		r := &retention.Retention{Pool: pool, Log: log.With("component", "retention"), RawDays: cfg.RawRetentionDays}
		start("retention", r.Run)
	}

	internal := app.InternalServer(cfg.InternalAddr, cfg.MetricsToken, reg, func(ctx context.Context) error {
		if err := pool.Ping(ctx); err != nil {
			return err
		}
		return rdb.Ping(ctx).Err()
	})
	go func() { _ = app.Serve(ctx, log, internal, 5*time.Second) }()

	log.Info("worker started", "regions", regions, "concurrency", cfg.WorkerConcurrency, "scheduler", cfg.SchedulerEnabled,
		"notifier", cfg.NotifierEnabled, "retention", cfg.RetentionEnabled, "live_notifications", cfg.NotifyLiveDelivery)
	<-ctx.Done()
	log.Info("shutdown requested; draining in-flight checks")
	wg.Wait()
	return nil
}
