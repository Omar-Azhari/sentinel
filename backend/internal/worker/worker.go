// Package worker consumes run IDs for one region, claims each run atomically
// in Postgres, executes the HTTP check with bounded concurrency and commits
// the result through the engine.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/checker"
	"sentinel/internal/engine"
	"sentinel/internal/model"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/platform/secretbox"
	"sentinel/internal/queue"
)

const Version = "1.0.0"

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Worker struct {
	ID          string
	Region      string
	Concurrency int
	LeaseGrace  time.Duration
	Pool        *pgxpool.Pool
	Queue       *queue.Queue
	Engine      *engine.Engine
	Checker     *checker.Checker
	Box         *secretbox.Box
	Log         *slog.Logger

	// SchedulerInfo, when set, is included in heartbeats.
	SchedulerInfo func() (time.Time, time.Duration)

	inflight   atomic.Int64
	processed  atomic.Int64
	duplicates atomic.Int64
	startedAt  time.Time

	checks     *metrics.Counter
	latency    *metrics.Histogram
	dupes      *metrics.Counter
	commitDur  *metrics.Histogram
	inflightG  *metrics.Gauge
	commitErrs *metrics.Counter
}

func New(id, region string, concurrency int, grace time.Duration, pool *pgxpool.Pool, q *queue.Queue, e *engine.Engine,
	c *checker.Checker, box *secretbox.Box, log *slog.Logger, reg *metrics.Registry) *Worker {
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	return &Worker{ID: id, Region: region, Concurrency: concurrency, LeaseGrace: grace, Pool: pool, Queue: q, Engine: e,
		Checker: c, Box: box, Log: log.With("worker_id", id, "region", region),
		checks:     reg.Counter("sentinel_checks_total", "Checks executed", "region", "outcome", "trigger"),
		latency:    reg.Histogram("sentinel_check_latency_seconds", "Observed check latency", metrics.DefaultLatencyBuckets, "region"),
		dupes:      reg.Counter("sentinel_duplicate_deliveries_total", "Queue deliveries dropped because the run was already claimed or finished", "region"),
		commitDur:  reg.Histogram("sentinel_result_commit_seconds", "Time to commit result + state transaction", metrics.DefaultLatencyBuckets),
		inflightG:  reg.Gauge("sentinel_worker_inflight", "Checks currently executing", "worker"),
		commitErrs: reg.Counter("sentinel_result_commit_errors_total", "Result transactions that failed and were left for redelivery"),
	}
}

// Run consumes until ctx is cancelled, then waits (bounded) for in-flight
// checks to finish so their results are not lost.
func (w *Worker) Run(ctx context.Context) error {
	w.startedAt = time.Now().UTC()
	if err := w.Queue.Ensure(ctx, w.Region); err != nil {
		return err
	}
	sem := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	// Work continues during shutdown with its own timeouts.
	workCtx := context.WithoutCancel(ctx)

	dispatch := func(msgs []queue.Message) {
		for _, m := range msgs {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			wg.Add(1)
			w.inflight.Add(1)
			w.inflightG.Set(float64(w.inflight.Load()), w.ID)
			go func(m queue.Message) {
				defer func() {
					<-sem
					w.inflight.Add(-1)
					w.inflightG.Set(float64(w.inflight.Load()), w.ID)
					wg.Done()
				}()
				w.handle(workCtx, m)
			}(m)
		}
	}

	go w.heartbeatLoop(ctx)

	// 1. Anything this consumer was handed before a restart.
	if msgs, err := w.Queue.ReadOwnPending(ctx, w.Region, w.ID, 100); err == nil && len(msgs) > 0 {
		w.Log.Info("resuming own pending deliveries after restart", "count", len(msgs))
		dispatch(msgs)
	}

	claimTicker := time.NewTicker(15 * time.Second)
	defer claimTicker.Stop()
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		select {
		case <-claimTicker.C:
			// 2. Take over deliveries stuck with dead consumers.
			if msgs, err := w.Queue.ClaimIdle(ctx, w.Region, w.ID, 60*time.Second, 50); err == nil && len(msgs) > 0 {
				w.Log.Info("claimed idle deliveries from other consumers", "count", len(msgs))
				dispatch(msgs)
			}
		default:
		}
		free := w.Concurrency - len(sem)
		if free <= 0 {
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
			}
			continue
		}
		msgs, err := w.Queue.Read(ctx, w.Region, w.ID, free, 2*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			w.Log.Warn("queue read failed", "err", err, "backoff", backoff.String())
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
			}
			if backoff < 10*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 500 * time.Millisecond
		dispatch(msgs)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		w.Log.Info("worker drained cleanly")
	case <-time.After(20 * time.Second):
		w.Log.Warn("shutdown timeout with checks in flight; their leases will expire and be retried", "inflight", w.inflight.Load())
	}
	w.writeHeartbeat(context.Background())
	return nil
}

type claimed struct {
	run              engine.RunRef
	attempt          int
	targetURL        string
	method           string
	expected         []int
	timeoutMs        int
	degradedMs       int
	followRedirects  bool
	config           model.MonitorConfig
	enabled, deleted bool
}

var errNotClaimable = errors.New("run not claimable")

// claim atomically moves a run to running with a fresh fencing token. It
// fails for runs that are finished, held by a live lease elsewhere, or out of
// attempts. Duplicate stream deliveries fail here and are dropped.
func (w *Worker) claim(ctx context.Context, runID string) (claimed, error) {
	var c claimed
	var cfg []byte
	err := w.Pool.QueryRow(ctx, `UPDATE scheduled_runs r SET status = 'running', attempts = r.attempts + 1,
			claim_token = gen_random_uuid(), claimed_by = $2, started_at = now(),
			lease_expires_at = now() + make_interval(secs => (m.timeout_ms + $3)::float8 / 1000)
		FROM monitors m
		WHERE r.id = $1 AND m.id = r.monitor_id
		  AND (r.status = 'queued' OR (r.status = 'running' AND r.lease_expires_at < now()))
		  AND r.attempts < r.max_attempts
		RETURNING r.id, r.workspace_id, r.monitor_id, r.region, r.trigger, r.scheduled_at, r.claim_token, r.attempts,
		          m.target_url, m.method, m.expected_status, m.timeout_ms, m.degraded_threshold_ms, m.follow_redirects,
		          m.config, m.enabled, m.deleted_at IS NOT NULL`,
		runID, w.ID, w.LeaseGrace.Milliseconds()).Scan(
		&c.run.ID, &c.run.WorkspaceID, &c.run.MonitorID, &c.run.Region, &c.run.Trigger, &c.run.ScheduledAt, &c.run.ClaimToken,
		&c.attempt, &c.targetURL, &c.method, &c.expected, &c.timeoutMs, &c.degradedMs, &c.followRedirects, &cfg, &c.enabled, &c.deleted)
	if db.IsNoRows(err) {
		return c, errNotClaimable
	}
	if err != nil {
		return c, err
	}
	_ = json.Unmarshal(cfg, &c.config)
	c.run.WorkerID = w.ID
	return c, nil
}

func (w *Worker) handle(ctx context.Context, m queue.Message) {
	log := w.Log.With("run_id", m.RunID, "stream_id", m.ID)
	if !uuidRe.MatchString(m.RunID) {
		log.Warn("dropping malformed queue message")
		_ = w.Queue.Ack(ctx, w.Region, m.ID)
		return
	}
	c, err := w.claim(ctx, m.RunID)
	if errors.Is(err, errNotClaimable) {
		w.duplicates.Add(1)
		w.dupes.Inc(w.Region)
		log.Debug("duplicate or stale delivery dropped")
		_ = w.Queue.Ack(ctx, w.Region, m.ID)
		return
	}
	if err != nil {
		log.Error("claim failed; leaving message for redelivery", "err", err)
		return
	}
	log = log.With("monitor_id", c.run.MonitorID, "attempt", c.attempt, "trigger", c.run.Trigger)

	if c.deleted || (!c.enabled && c.run.Trigger == "schedule") {
		_, _ = w.Pool.Exec(ctx, `UPDATE scheduled_runs SET status = 'abandoned', finished_at = now(), lease_expires_at = NULL,
			last_error = 'monitor paused or deleted before execution' WHERE id = $1 AND claim_token = $2`, c.run.ID, c.run.ClaimToken)
		_ = w.Queue.Ack(ctx, w.Region, m.ID)
		return
	}

	headers := map[string]string{}
	for k, v := range c.config.Headers {
		headers[k] = v
	}
	var hName string
	var hEnc []byte
	if err := w.Pool.QueryRow(ctx, `SELECT header_name, header_value_enc FROM monitor_secrets WHERE monitor_id = $1`, c.run.MonitorID).
		Scan(&hName, &hEnc); err == nil {
		if v, err := w.Box.Open(hEnc, []byte(c.run.MonitorID)); err == nil {
			headers[hName] = string(v)
		} else {
			log.Error("monitor secret could not be decrypted; checking without it")
		}
	}

	res := w.Checker.Check(ctx, checker.Request{
		URL: c.targetURL, Method: c.method, Timeout: time.Duration(c.timeoutMs) * time.Millisecond,
		ExpectedStatus: c.expected, DegradedThreshold: time.Duration(c.degradedMs) * time.Millisecond,
		FollowRedirects: c.followRedirects, Headers: headers,
	})
	w.checks.Inc(w.Region, string(res.Outcome), c.run.Trigger)
	if res.LatencyMs != nil {
		w.latency.Observe(float64(*res.LatencyMs)/1000, w.Region)
	}

	// Transient database errors are retried in-process with backoff; if they
	// persist the message stays pending and the run's lease expires, so
	// another attempt happens later (bounded by max_attempts).
	var out engine.Outcome
	start := time.Now()
	for attempt := 1; attempt <= 3; attempt++ {
		out, err = w.Engine.ProcessResult(ctx, c.run, res)
		if err == nil || errors.Is(err, engine.ErrLeaseLost) {
			break
		}
		log.Warn("result commit failed", "err", err, "commit_attempt", attempt)
		time.Sleep(time.Duration(attempt*attempt) * 200 * time.Millisecond)
	}
	w.commitDur.Observe(time.Since(start).Seconds())
	switch {
	case errors.Is(err, engine.ErrLeaseLost):
		w.duplicates.Add(1)
		w.dupes.Inc(w.Region)
		log.Warn("lease lost before commit; result discarded")
		_ = w.Queue.Ack(ctx, w.Region, m.ID)
		return
	case err != nil:
		w.commitErrs.Inc()
		_, _ = w.Pool.Exec(ctx, `UPDATE scheduled_runs SET last_error = $2 WHERE id = $1`, c.run.ID, "result commit failed: "+err.Error())
		log.Error("giving up on commit for now; will be redelivered", "err", err)
		return
	}
	_ = w.Queue.Ack(ctx, w.Region, m.ID)
	w.processed.Add(1)
	attrs := []any{"outcome", res.Outcome, "latency_ms", res.LatencyMs, "status_before", out.StatusBefore, "status_after", out.StatusAfter}
	if out.OpenedIncidentID != "" {
		attrs = append(attrs, "incident_opened", out.OpenedIncidentID)
	}
	if out.ResolvedIncident != "" {
		attrs = append(attrs, "incident_resolved", out.ResolvedIncident)
	}
	if out.OpenedIncidentID != "" || out.ResolvedIncident != "" || out.StatusBefore != out.StatusAfter {
		log.Info("check committed with state change", attrs...)
	} else {
		log.Debug("check committed", attrs...)
	}
}

func (w *Worker) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	w.writeHeartbeat(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.writeHeartbeat(ctx)
		}
	}
}

func (w *Worker) writeHeartbeat(ctx context.Context) {
	var tick *time.Time
	var lag *int
	if w.SchedulerInfo != nil {
		t, l := w.SchedulerInfo()
		if !t.IsZero() {
			tt := t.UTC()
			tick = &tt
			ms := int(l.Milliseconds())
			lag = &ms
		}
	}
	_, err := w.Pool.Exec(ctx, `INSERT INTO worker_heartbeats (worker_id, region, version, started_at, last_seen_at, inflight, concurrency,
			processed, duplicates_dropped, scheduler_last_tick, scheduler_lag_ms)
		VALUES ($1, $2, $3, $4, now(), $5, $6, $7, $8, $9, $10)
		ON CONFLICT (worker_id) DO UPDATE SET region = EXCLUDED.region, version = EXCLUDED.version, started_at = EXCLUDED.started_at,
			last_seen_at = now(), inflight = EXCLUDED.inflight, concurrency = EXCLUDED.concurrency, processed = EXCLUDED.processed,
			duplicates_dropped = EXCLUDED.duplicates_dropped, scheduler_last_tick = EXCLUDED.scheduler_last_tick,
			scheduler_lag_ms = EXCLUDED.scheduler_lag_ms`,
		w.ID, w.Region, Version, w.startedAt, w.inflight.Load(), w.Concurrency, w.processed.Load(), w.duplicates.Load(), tick, lag)
	if err != nil && ctx.Err() == nil {
		w.Log.Warn("heartbeat failed", "err", err)
	}
}

// Stats exposes counters for tests.
func (w *Worker) Stats() (processed, duplicates int64) {
	return w.processed.Load(), w.duplicates.Load()
}
