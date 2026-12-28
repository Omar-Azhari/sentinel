// Package retention rolls raw check results into hourly histograms and
// deletes raw data past RAW_RETENTION_DAYS. Rollups are kept indefinitely
// (they are ~1 row per monitor-region-hour).
package retention

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/domain"
)

type Retention struct {
	Pool    *pgxpool.Pool
	Log     *slog.Logger
	RawDays int
}

type Result struct {
	RolledUpRows    int64
	DeletedRuns     int64
	DeletedEvents   int64
	DeletedSessions int64
	OldestRawCutoff time.Time
}

// histogramSQL builds the ARRAY[...] of FILTER counts matching domain.LatencyBucketBounds.
func histogramSQL() string {
	parts := make([]string, 0, len(domain.LatencyBucketBounds)+1)
	lower := -1
	for _, b := range domain.LatencyBucketBounds {
		parts = append(parts, fmt.Sprintf("count(*) FILTER (WHERE latency_ms > %d AND latency_ms <= %d)::int", lower, b))
		lower = b
	}
	parts = append(parts, fmt.Sprintf("count(*) FILTER (WHERE latency_ms > %d)::int", lower))
	return "ARRAY[" + strings.Join(parts, ", ") + "]"
}

// Rollup recomputes hourly buckets in [from, to). Re-running is idempotent
// (upsert), so the most recent hours can be refreshed every pass.
func (r *Retention) Rollup(ctx context.Context, from, to time.Time) (int64, error) {
	tag, err := r.Pool.Exec(ctx, `
		INSERT INTO check_rollups_hourly (monitor_id, workspace_id, region, bucket_start, total, up, degraded, down,
			latency_count, latency_sum, latency_max, latency_buckets, computed_at)
		SELECT monitor_id, workspace_id, region, date_trunc('hour', checked_at) AS bucket,
			count(*)::int,
			count(*) FILTER (WHERE outcome = 'up')::int,
			count(*) FILTER (WHERE outcome = 'degraded')::int,
			count(*) FILTER (WHERE outcome = 'down')::int,
			count(latency_ms)::int, COALESCE(sum(latency_ms), 0)::bigint, max(latency_ms),
			`+histogramSQL()+`, now()
		FROM check_results
		WHERE trigger IN ('schedule', 'seed') AND checked_at >= $1 AND checked_at < $2
		GROUP BY 1, 2, 3, 4
		ON CONFLICT (monitor_id, region, bucket_start) DO UPDATE SET
			total = EXCLUDED.total, up = EXCLUDED.up, degraded = EXCLUDED.degraded, down = EXCLUDED.down,
			latency_count = EXCLUDED.latency_count, latency_sum = EXCLUDED.latency_sum, latency_max = EXCLUDED.latency_max,
			latency_buckets = EXCLUDED.latency_buckets, computed_at = now()`, from, to)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Pass rolls up everything not yet rolled up (bounded to the retention
// window plus a day), refreshes the last two hours, then deletes expired raw
// data in batches.
func (r *Retention) Pass(ctx context.Context) (Result, error) {
	var res Result
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(r.RawDays) * 24 * time.Hour).Truncate(time.Hour)
	res.OldestRawCutoff = cutoff

	var watermark *time.Time
	if err := r.Pool.QueryRow(ctx, `SELECT max(bucket_start) FROM check_rollups_hourly`).Scan(&watermark); err != nil {
		return res, err
	}
	var from time.Time
	if watermark != nil {
		from = watermark.Add(-2 * time.Hour)
	} else {
		// First pass: roll up everything that exists before any deletion.
		var oldest *time.Time
		if err := r.Pool.QueryRow(ctx, `SELECT min(checked_at) FROM check_results`).Scan(&oldest); err != nil {
			return res, err
		}
		if oldest == nil {
			from = now.Add(-time.Hour)
		} else {
			from = oldest.Truncate(time.Hour)
		}
	}
	n, err := r.Rollup(ctx, from, now)
	if err != nil {
		return res, fmt.Errorf("rollup: %w", err)
	}
	res.RolledUpRows = n

	// Only delete raw rows whose hour has a rollup (always true for hours
	// older than the window computed above). Runs cascade to results.
	for {
		tag, err := r.Pool.Exec(ctx, `DELETE FROM scheduled_runs WHERE id IN (
			SELECT id FROM scheduled_runs WHERE created_at < $1 AND status IN ('completed', 'failed', 'abandoned')
			  AND scheduled_at < $1 LIMIT 5000)`, cutoff)
		if err != nil {
			return res, err
		}
		res.DeletedRuns += tag.RowsAffected()
		if tag.RowsAffected() < 5000 || ctx.Err() != nil {
			break
		}
	}
	tag, err := r.Pool.Exec(ctx, `DELETE FROM workspace_events WHERE at < now() - interval '30 days'`)
	if err != nil {
		return res, err
	}
	res.DeletedEvents = tag.RowsAffected()
	tag, err = r.Pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`)
	if err != nil {
		return res, err
	}
	res.DeletedSessions = tag.RowsAffected()
	_, _ = r.Pool.Exec(ctx, `DELETE FROM worker_heartbeats WHERE last_seen_at < now() - interval '1 day'`)
	return res, nil
}

func (r *Retention) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		res, err := r.Pass(ctx)
		if err != nil && ctx.Err() == nil {
			r.Log.Error("retention pass failed", "err", err)
		} else if err == nil {
			r.Log.Info("retention pass", "rolled_up", res.RolledUpRows, "deleted_runs", res.DeletedRuns,
				"deleted_events", res.DeletedEvents, "raw_cutoff", res.OldestRawCutoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
