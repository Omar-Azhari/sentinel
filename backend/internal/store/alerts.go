package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/model"
	"sentinel/internal/platform/db"
)

func (s *Store) Channels(ctx context.Context, wsID string) ([]model.Channel, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, workspace_id, name, type, target_hint, delivery_mode, enabled, created_at
		FROM notification_channels WHERE workspace_id = $1 ORDER BY created_at`, wsID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.Channel, error) {
		var c model.Channel
		err := r.Scan(&c.ID, &c.WorkspaceID, &c.Name, &c.Type, &c.TargetHint, &c.DeliveryMode, &c.Enabled, &c.CreatedAt)
		return c, err
	})
}

func (s *Store) Channel(ctx context.Context, q db.Querier, wsID, id string) (model.Channel, error) {
	if q == nil {
		q = s.Pool
	}
	var c model.Channel
	err := q.QueryRow(ctx, `SELECT id, workspace_id, name, type, target_hint, delivery_mode, enabled, created_at, secret_enc
		FROM notification_channels WHERE workspace_id = $1 AND id = $2`, wsID, id).
		Scan(&c.ID, &c.WorkspaceID, &c.Name, &c.Type, &c.TargetHint, &c.DeliveryMode, &c.Enabled, &c.CreatedAt, &c.SecretEnc)
	return c, notFound(err)
}

// InsertChannel stores the destination encrypted; the id is generated first
// so it can be bound into the ciphertext as associated data.
func (s *Store) InsertChannel(ctx context.Context, tx pgx.Tx, c model.Channel, seal func(id string) ([]byte, error)) (string, error) {
	var id string
	if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()`).Scan(&id); err != nil {
		return "", err
	}
	enc, err := seal(id)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO notification_channels (id, workspace_id, name, type, target_hint, secret_enc, delivery_mode, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, c.WorkspaceID, c.Name, c.Type, c.TargetHint, enc, c.DeliveryMode, c.Enabled)
	return id, err
}

func (s *Store) UpdateChannel(ctx context.Context, tx pgx.Tx, c model.Channel) error {
	_, err := tx.Exec(ctx, `UPDATE notification_channels SET name = $3, target_hint = $4, secret_enc = $5, delivery_mode = $6, enabled = $7
		WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, c.ID, c.Name, c.TargetHint, c.SecretEnc, c.DeliveryMode, c.Enabled)
	return err
}

func (s *Store) DeleteChannel(ctx context.Context, wsID, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM notification_channels WHERE workspace_id = $1 AND id = $2`, wsID, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

const ruleSelect = `SELECT r.id, r.workspace_id, r.name, r.enabled, r.channel_id, c.name, r.service_id, r.min_severity, r.events,
	r.cooldown_seconds, r.created_at, r.updated_at FROM alert_rules r JOIN notification_channels c ON c.id = r.channel_id`

func scanRule(r pgx.Row) (model.AlertRule, error) {
	var a model.AlertRule
	err := r.Scan(&a.ID, &a.WorkspaceID, &a.Name, &a.Enabled, &a.ChannelID, &a.ChannelName, &a.ServiceID, &a.MinSeverity, &a.Events,
		&a.CooldownSeconds, &a.CreatedAt, &a.UpdatedAt)
	return a, err
}

func (s *Store) Rules(ctx context.Context, wsID string) ([]model.AlertRule, error) {
	rows, err := s.Pool.Query(ctx, ruleSelect+` WHERE r.workspace_id = $1 ORDER BY r.created_at`, wsID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.AlertRule, error) { return scanRule(r) })
}

func (s *Store) Rule(ctx context.Context, wsID, id string) (model.AlertRule, error) {
	r, err := scanRule(s.Pool.QueryRow(ctx, ruleSelect+` WHERE r.workspace_id = $1 AND r.id = $2`, wsID, id))
	return r, notFound(err)
}

func (s *Store) InsertRule(ctx context.Context, r model.AlertRule) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `INSERT INTO alert_rules (workspace_id, name, enabled, channel_id, service_id, min_severity, events, cooldown_seconds)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`, r.WorkspaceID, r.Name, r.Enabled, r.ChannelID, r.ServiceID, r.MinSeverity,
		r.Events, r.CooldownSeconds).Scan(&id)
	return id, err
}

func (s *Store) UpdateRule(ctx context.Context, r model.AlertRule) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE alert_rules SET name = $3, enabled = $4, channel_id = $5, service_id = $6, min_severity = $7,
		events = $8, cooldown_seconds = $9, updated_at = now() WHERE workspace_id = $1 AND id = $2`,
		r.WorkspaceID, r.ID, r.Name, r.Enabled, r.ChannelID, r.ServiceID, r.MinSeverity, r.Events, r.CooldownSeconds)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) DeleteRule(ctx context.Context, wsID, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM alert_rules WHERE workspace_id = $1 AND id = $2`, wsID, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// System status -----------------------------------------------------------------

type RunCounts struct {
	Queued         int        `json:"queued"`
	Running        int        `json:"running"`
	Failed24h      int        `json:"failed_24h"`
	Abandoned24h   int        `json:"abandoned_24h"`
	Completed1h    int        `json:"completed_1h"`
	OldestQueuedAt *time.Time `json:"oldest_queued_at"`
	ExpiredLeases  int        `json:"expired_leases"`
	PendingNotify  int        `json:"pending_notifications"`
	DeadNotify24h  int        `json:"dead_notifications_24h"`
}

// RunCounts is global (queue health is shared infrastructure) but contains
// only counts, never other workspaces' data.
func (s *Store) RunCounts(ctx context.Context) (RunCounts, error) {
	var c RunCounts
	err := s.Pool.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE status = 'queued'),
			count(*) FILTER (WHERE status = 'running'),
			count(*) FILTER (WHERE status = 'failed' AND created_at > now() - interval '24 hours'),
			count(*) FILTER (WHERE status = 'abandoned' AND created_at > now() - interval '24 hours'),
			count(*) FILTER (WHERE status = 'completed' AND finished_at > now() - interval '1 hour'),
			min(scheduled_at) FILTER (WHERE status = 'queued'),
			count(*) FILTER (WHERE status = 'running' AND lease_expires_at < now())
		FROM scheduled_runs WHERE created_at > now() - interval '24 hours' OR status IN ('queued', 'running')`).
		Scan(&c.Queued, &c.Running, &c.Failed24h, &c.Abandoned24h, &c.Completed1h, &c.OldestQueuedAt, &c.ExpiredLeases)
	if err != nil {
		return c, err
	}
	err = s.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'dead' AND created_at > now() - interval '24 hours') FROM notification_attempts`).
		Scan(&c.PendingNotify, &c.DeadNotify24h)
	return c, err
}

func (s *Store) Heartbeats(ctx context.Context) ([]model.WorkerHeartbeat, error) {
	rows, err := s.Pool.Query(ctx, `SELECT worker_id, region, version, started_at, last_seen_at, inflight, concurrency, processed,
		duplicates_dropped, scheduler_last_tick, scheduler_lag_ms FROM worker_heartbeats
		WHERE last_seen_at > now() - interval '1 hour' ORDER BY region, worker_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.WorkerHeartbeat, error) {
		var h model.WorkerHeartbeat
		err := r.Scan(&h.WorkerID, &h.Region, &h.Version, &h.StartedAt, &h.LastSeenAt, &h.Inflight, &h.Concurrency, &h.Processed,
			&h.DuplicatesDropped, &h.SchedulerLastTick, &h.SchedulerLagMs)
		return h, err
	})
}

type ProblemRun struct {
	ID          string     `json:"id"`
	MonitorID   string     `json:"monitor_id"`
	MonitorName string     `json:"monitor_name"`
	Region      string     `json:"region"`
	Trigger     string     `json:"trigger"`
	Status      string     `json:"status"`
	Attempts    int        `json:"attempts"`
	ScheduledAt time.Time  `json:"scheduled_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	LastError   *string    `json:"last_error"`
}

// ProblemRuns lists this workspace's recent failed/abandoned runs (dead letters).
func (s *Store) ProblemRuns(ctx context.Context, wsID string, limit int) ([]ProblemRun, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id, r.monitor_id, m.name, r.region, r.trigger, r.status, r.attempts, r.scheduled_at, r.finished_at, r.last_error
		FROM scheduled_runs r JOIN monitors m ON m.id = r.monitor_id
		WHERE r.workspace_id = $1 AND r.status IN ('failed', 'abandoned') AND r.created_at > now() - interval '24 hours'
		ORDER BY r.scheduled_at DESC LIMIT $2`, wsID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProblemRun, error) {
		var p ProblemRun
		err := r.Scan(&p.ID, &p.MonitorID, &p.MonitorName, &p.Region, &p.Trigger, &p.Status, &p.Attempts, &p.ScheduledAt, &p.FinishedAt, &p.LastError)
		return p, err
	})
}

// RecentCompletedRuns is used by the demo duplicate-injection control.
func (s *Store) RecentCompletedRuns(ctx context.Context, wsID string, limit int) ([][2]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, region FROM scheduled_runs WHERE workspace_id = $1 AND status = 'completed' AND trigger = 'schedule'
		ORDER BY finished_at DESC LIMIT $2`, wsID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var x [2]string
		err := r.Scan(&x[0], &x[1])
		return x, err
	})
}
