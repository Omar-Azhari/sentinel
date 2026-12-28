// Package scheduler turns monitor intervals into scheduled_runs rows and
// dispatches them. It is safe to run in several worker processes at once:
// due monitors are claimed with FOR UPDATE SKIP LOCKED and runs are keyed by
// (monitor, region, trigger, scheduled_at).
package scheduler

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/platform/db"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/queue"
)

type Scheduler struct {
	Pool       *pgxpool.Pool
	Queue      *queue.Queue
	Log        *slog.Logger
	MaxBacklog int64
	BatchSize  int

	created, skipped, missed, backpressure, requeued, abandoned, expired, failed *metrics.Counter
	lag                                                                          *metrics.Gauge

	// mu guards the fields below: Tick may run concurrently with itself and
	// with the heartbeat that reports LastTick.
	mu                  sync.Mutex
	lastTick            time.Time
	lastLag             time.Duration
	lastBackpressureLog time.Time
}

// LastTick returns when the most recent tick finished and how late the most
// overdue monitor was at that tick.
func (s *Scheduler) LastTick() (time.Time, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastTick, s.lastLag
}

func New(pool *pgxpool.Pool, q *queue.Queue, log *slog.Logger, reg *metrics.Registry, maxBacklog int64) *Scheduler {
	s := &Scheduler{Pool: pool, Queue: q, Log: log, MaxBacklog: maxBacklog, BatchSize: 200}
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	s.created = reg.Counter("sentinel_scheduler_runs_created_total", "Scheduled runs created", "region")
	s.skipped = reg.Counter("sentinel_scheduler_slots_skipped_total", "Slots skipped because a run for the monitor/region was still active")
	s.missed = reg.Counter("sentinel_scheduler_slots_missed_total", "Slots not back-filled after the scheduler fell behind")
	s.backpressure = reg.Counter("sentinel_scheduler_backpressure_total", "Ticks skipped because the queued backlog exceeded MAX_QUEUE_BACKLOG")
	s.requeued = reg.Counter("sentinel_queue_requeued_total", "Queued runs re-dispatched by the reconciler")
	s.abandoned = reg.Counter("sentinel_runs_abandoned_total", "Runs abandoned because they did not start within two intervals")
	s.expired = reg.Counter("sentinel_leases_expired_total", "Running runs whose worker lease expired")
	s.failed = reg.Counter("sentinel_runs_failed_total", "Runs that exhausted max attempts")
	s.lag = reg.Gauge("sentinel_scheduler_lag_seconds", "How late the most overdue monitor was at the last tick")
	return s
}

type TickResult struct {
	Created      int
	Skipped      int
	Missed       int
	Backpressure bool
	Lag          time.Duration
}

type createdRun struct{ id, region string }

// Tick schedules every due monitor once. Missed slots are skipped, never
// back-filled: after downtime each monitor runs once and resumes its cadence,
// so restarts cannot cause bursts.
func (s *Scheduler) Tick(ctx context.Context) (TickResult, error) {
	var res TickResult
	var backlog int64
	if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM scheduled_runs WHERE status = 'queued'`).Scan(&backlog); err != nil {
		return res, err
	}
	if s.MaxBacklog > 0 && backlog > s.MaxBacklog {
		res.Backpressure = true
		s.backpressure.Inc()
		s.mu.Lock()
		logIt := time.Since(s.lastBackpressureLog) > 30*time.Second
		if logIt {
			s.lastBackpressureLog = time.Now()
		}
		s.mu.Unlock()
		if logIt {
			s.Log.Warn("scheduler backpressure: backlog over limit, not scheduling", "backlog", backlog, "limit", s.MaxBacklog)
		}
		return res, nil
	}

	var created []createdRun
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		created = created[:0]
		res = TickResult{}
		rows, err := tx.Query(ctx, `SELECT id, workspace_id, interval_seconds, regions, next_run_at, now()
			FROM monitors WHERE enabled AND deleted_at IS NULL AND next_run_at <= now()
			ORDER BY next_run_at LIMIT $1 FOR UPDATE SKIP LOCKED`, s.BatchSize)
		if err != nil {
			return err
		}
		type due struct {
			id, ws   string
			interval int
			regions  []string
			next     time.Time
			now      time.Time
		}
		var list []due
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.ws, &d.interval, &d.regions, &d.next, &d.now); err != nil {
				rows.Close()
				return err
			}
			list = append(list, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, d := range list {
			if lag := d.now.Sub(d.next); lag > res.Lag {
				res.Lag = lag
			}
			slot := d.next.Truncate(time.Millisecond)
			for _, region := range d.regions {
				var id string
				err := tx.QueryRow(ctx, `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at)
					VALUES ($1, $2, $3, 'schedule', $4) ON CONFLICT DO NOTHING RETURNING id`, d.ws, d.id, region, slot).Scan(&id)
				if db.IsNoRows(err) {
					res.Skipped++
					continue
				}
				if err != nil {
					return err
				}
				created = append(created, createdRun{id: id, region: region})
			}
			interval := time.Duration(d.interval) * time.Second
			k := int64(d.now.Sub(slot)/interval) + 1
			res.Missed += int(k - 1)
			next := slot.Add(time.Duration(k) * interval)
			if _, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = $2 WHERE id = $1`, d.id, next); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	res.Created = len(created)
	s.skipped.Add(float64(res.Skipped))
	s.missed.Add(float64(res.Missed))
	s.lag.Set(res.Lag.Seconds())
	s.mu.Lock()
	s.lastTick = time.Now()
	s.lastLag = res.Lag
	s.mu.Unlock()

	var enqueued []string
	for _, r := range created {
		s.created.Inc(r.region)
		if err := s.Queue.Enqueue(ctx, r.region, r.id); err != nil {
			// Leave enqueued_at NULL; the reconciler will dispatch it.
			s.Log.Warn("enqueue failed; reconciler will retry", "run_id", r.id, "err", err)
			continue
		}
		enqueued = append(enqueued, r.id)
	}
	if len(enqueued) > 0 {
		if _, err := s.Pool.Exec(ctx, `UPDATE scheduled_runs SET enqueued_at = now() WHERE id = ANY($1::uuid[]) AND status = 'queued'`, enqueued); err != nil {
			return res, err
		}
	}
	return res, nil
}

type ReconcileResult struct {
	LeasesExpired int
	Failed        int
	Abandoned     int
	Requeued      int
}

// Reconcile repairs the gaps between Postgres and Redis:
//   - running runs whose lease expired (worker crashed) are requeued, or
//     marked failed after max_attempts;
//   - queued runs that are older than two intervals are abandoned (a no-data
//     slot, never counted as down);
//   - queued runs that never reached Redis, or were lost from it, are
//     re-dispatched. Re-dispatch can create duplicate messages; the worker's
//     atomic claim makes them no-ops.
func (s *Scheduler) Reconcile(ctx context.Context) (ReconcileResult, error) {
	var r ReconcileResult
	rows, err := s.Pool.Query(ctx, `UPDATE scheduled_runs SET
			status = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'queued' END,
			finished_at = CASE WHEN attempts >= max_attempts THEN now() ELSE NULL END,
			claim_token = NULL, enqueued_at = NULL, lease_expires_at = NULL,
			last_error = CASE WHEN attempts >= max_attempts
				THEN 'gave up after ' || attempts || ' attempts: worker lease expired'
				ELSE 'worker lease expired after attempt ' || attempts || '; requeued' END
		WHERE status = 'running' AND lease_expires_at < now() - interval '2 seconds'
		RETURNING status`)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var st string
		if err := rows.Scan(&st); err != nil {
			rows.Close()
			return r, err
		}
		r.LeasesExpired++
		if st == "failed" {
			r.Failed++
		}
	}
	rows.Close()
	s.expired.Add(float64(r.LeasesExpired))
	s.failed.Add(float64(r.Failed))

	tag, err := s.Pool.Exec(ctx, `UPDATE scheduled_runs r SET status = 'abandoned', finished_at = now(),
			last_error = 'not started within two intervals; slot skipped and treated as no data'
		FROM monitors m
		WHERE m.id = r.monitor_id AND r.status = 'queued'
		  AND r.scheduled_at < now() - make_interval(secs => CASE WHEN r.trigger = 'manual' THEN 300 ELSE greatest(m.interval_seconds * 2, 60) END)`)
	if err != nil {
		return r, err
	}
	r.Abandoned = int(tag.RowsAffected())
	s.abandoned.Add(float64(r.Abandoned))

	rows, err = s.Pool.Query(ctx, `SELECT id, region FROM scheduled_runs
		WHERE status = 'queued' AND (enqueued_at IS NULL OR enqueued_at < now() - interval '45 seconds')
		ORDER BY scheduled_at LIMIT 500`)
	if err != nil {
		return r, err
	}
	var toSend []createdRun
	for rows.Next() {
		var c createdRun
		if err := rows.Scan(&c.id, &c.region); err != nil {
			rows.Close()
			return r, err
		}
		toSend = append(toSend, c)
	}
	rows.Close()
	var sent []string
	for _, c := range toSend {
		if err := s.Queue.Enqueue(ctx, c.region, c.id); err != nil {
			s.Log.Warn("reconcile enqueue failed", "run_id", c.id, "err", err)
			break
		}
		sent = append(sent, c.id)
	}
	if len(sent) > 0 {
		if _, err := s.Pool.Exec(ctx, `UPDATE scheduled_runs SET enqueued_at = now() WHERE id = ANY($1::uuid[])`, sent); err != nil {
			return r, err
		}
	}
	r.Requeued = len(sent)
	s.requeued.Add(float64(r.Requeued))
	if r.LeasesExpired+r.Abandoned+r.Requeued > 0 {
		s.Log.Info("reconciled runs", "leases_expired", r.LeasesExpired, "failed", r.Failed, "abandoned", r.Abandoned, "requeued", r.Requeued)
	}
	return r, nil
}

// Run ticks every second and reconciles every 15 seconds until ctx ends.
func (s *Scheduler) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	rec := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	defer rec.Stop()
	if _, err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
		s.Log.Error("initial reconcile failed", "err", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if _, err := s.Tick(ctx); err != nil && ctx.Err() == nil {
				s.Log.Error("scheduler tick failed", "err", err)
			}
		case <-rec.C:
			if _, err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
				s.Log.Error("reconcile failed", "err", err)
			}
		}
	}
}
