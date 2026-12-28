package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/model"
)

// SummaryChecks returns up to 300 checks from the hour before the first
// failure (oldest first) plus up to 600 of the most recent checks during the
// incident, and exact counts for the incident window.
func (s *Store) SummaryChecks(ctx context.Context, wsID string, inc model.Incident) (checks []model.CheckResult, total, failed int, err error) {
	if inc.MonitorID == nil {
		return nil, 0, 0, nil
	}
	start := inc.OpenedAt
	if inc.FirstFailureAt != nil {
		start = *inc.FirstFailureAt
	}
	collect := func(sql string, args ...any) error {
		rows, err := s.Pool.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.CheckResult, error) { return scanCheck(r) })
		checks = append(checks, got...)
		return err
	}
	if err = collect(`SELECT `+checkCols+` FROM (SELECT * FROM check_results
		WHERE workspace_id = $1 AND monitor_id = $2 AND checked_at >= $3::timestamptz - interval '60 minutes' AND checked_at < $3::timestamptz
		ORDER BY checked_at DESC LIMIT 300) x ORDER BY checked_at`, wsID, *inc.MonitorID, start); err != nil {
		return
	}
	if err = collect(`SELECT `+checkCols+` FROM check_results
		WHERE workspace_id = $1 AND monitor_id = $2 AND checked_at >= $3::timestamptz AND ($4::timestamptz IS NULL OR checked_at <= $4::timestamptz)
		ORDER BY checked_at DESC LIMIT 600`, wsID, *inc.MonitorID, start, inc.ResolvedAt); err != nil {
		return
	}
	err = s.Pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE outcome = 'down') FROM check_results
		WHERE workspace_id = $1 AND monitor_id = $2 AND trigger IN ('schedule', 'seed') AND checked_at >= $3::timestamptz
		  AND ($4::timestamptz IS NULL OR checked_at <= $4::timestamptz)`, wsID, *inc.MonitorID, start, inc.ResolvedAt).Scan(&total, &failed)
	return
}

type RelatedIncident struct {
	ID          string
	Number      int
	Title       string
	ServiceName string
	OpenedAt    time.Time
}

// RelatedIncidents lists other incidents in the same workspace opened within 10 minutes.
func (s *Store) RelatedIncidents(ctx context.Context, wsID string, inc model.Incident) ([]RelatedIncident, error) {
	rows, err := s.Pool.Query(ctx, `SELECT i.id, i.number, i.title, COALESCE(sv.name, ''), i.opened_at FROM incidents i
		LEFT JOIN services sv ON sv.id = i.service_id
		WHERE i.workspace_id = $1 AND i.id <> $2 AND i.opened_at BETWEEN $3::timestamptz - interval '10 minutes' AND $3::timestamptz + interval '10 minutes'
		ORDER BY i.opened_at LIMIT 5`, wsID, inc.ID, inc.OpenedAt)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RelatedIncident, error) {
		var x RelatedIncident
		err := r.Scan(&x.ID, &x.Number, &x.Title, &x.ServiceName, &x.OpenedAt)
		return x, err
	})
}

// MonitorChangesBefore lists monitor configuration changes in the hour before t.
func (s *Store) MonitorChangesBefore(ctx context.Context, wsID, monitorID string, t time.Time) ([]model.AuditEntry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT a.id, a.actor_user_id, u.name, a.action, a.target_type, a.target_id, a.at, a.ip, a.request_id, a.details
		FROM audit_log a LEFT JOIN users u ON u.id = a.actor_user_id
		WHERE a.workspace_id = $1 AND a.target_id = $2 AND a.action IN ('monitor.update', 'monitor.create')
		  AND a.at BETWEEN $3::timestamptz - interval '1 hour' AND $3::timestamptz ORDER BY a.at DESC LIMIT 5`, wsID, monitorID, t)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.AuditEntry, error) {
		var a model.AuditEntry
		err := r.Scan(&a.ID, &a.ActorUserID, &a.ActorName, &a.Action, &a.TargetType, &a.TargetID, &a.At, &a.IP, &a.RequestID, &a.Details)
		return a, err
	})
}
