package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/model"
	"sentinel/internal/platform/db"
)

const incidentSelect = `SELECT i.id, i.workspace_id, i.number, i.monitor_id, m.name, i.service_id, s.name, i.title, i.severity, i.status,
	i.recovery_state, i.opened_at, i.first_failure_at, i.last_failure_at, i.failure_count, i.trigger_run_id, i.acknowledged_at,
	i.acknowledged_by, i.assignee_user_id, au.name, i.resolved_at, i.resolved_by, i.resolution, i.synthetic,
	extract(epoch FROM COALESCE(i.resolved_at, now()) - i.opened_at)::bigint
	FROM incidents i
	LEFT JOIN monitors m ON m.id = i.monitor_id
	LEFT JOIN services s ON s.id = i.service_id
	LEFT JOIN users au ON au.id = i.assignee_user_id`

func scanIncident(r pgx.Row) (model.Incident, error) {
	var i model.Incident
	err := r.Scan(&i.ID, &i.WorkspaceID, &i.Number, &i.MonitorID, &i.MonitorName, &i.ServiceID, &i.ServiceName, &i.Title, &i.Severity,
		&i.Status, &i.RecoveryState, &i.OpenedAt, &i.FirstFailureAt, &i.LastFailureAt, &i.FailureCount, &i.TriggerRunID,
		&i.AcknowledgedAt, &i.AcknowledgedBy, &i.AssigneeUserID, &i.AssigneeName, &i.ResolvedAt, &i.ResolvedBy, &i.Resolution,
		&i.Synthetic, &i.DurationSeconds)
	return i, err
}

type IncidentFilter struct {
	Status    string // active | resolved | all
	Severity  string
	ServiceID string
	MonitorID string
	Page      int
	PageSize  int
}

// ListIncidents orders the queue for triage: unacknowledged first, then
// acknowledged, by severity, then most recent.
func (s *Store) ListIncidents(ctx context.Context, wsID string, f IncidentFilter) ([]model.Incident, int, error) {
	if f.PageSize <= 0 || f.PageSize > 100 {
		f.PageSize = 25
	}
	if f.Page < 1 {
		f.Page = 1
	}
	args := []any{wsID}
	where := []string{"i.workspace_id = $1"}
	switch f.Status {
	case "resolved":
		where = append(where, "i.status = 'resolved'")
	case "all":
	default:
		where = append(where, "i.status <> 'resolved'")
	}
	if f.Severity != "" {
		args = append(args, f.Severity)
		where = append(where, fmt.Sprintf("i.severity = $%d", len(args)))
	}
	if f.ServiceID != "" {
		args = append(args, f.ServiceID)
		where = append(where, fmt.Sprintf("i.service_id = $%d::uuid", len(args)))
	}
	if f.MonitorID != "" {
		args = append(args, f.MonitorID)
		where = append(where, fmt.Sprintf("i.monitor_id = $%d::uuid", len(args)))
	}
	var total int
	if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM incidents i WHERE `+strings.Join(where, " AND "), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.PageSize, (f.Page-1)*f.PageSize)
	rows, err := s.Pool.Query(ctx, incidentSelect+` WHERE `+strings.Join(where, " AND ")+
		fmt.Sprintf(` ORDER BY CASE i.status WHEN 'open' THEN 0 WHEN 'acknowledged' THEN 1 ELSE 2 END, i.severity, i.opened_at DESC
		LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.Incident, error) { return scanIncident(r) })
	return items, total, err
}

func (s *Store) Incident(ctx context.Context, q db.Querier, wsID, id string) (model.Incident, error) {
	if q == nil {
		q = s.Pool
	}
	i, err := scanIncident(q.QueryRow(ctx, incidentSelect+` WHERE i.workspace_id = $1 AND i.id = $2`, wsID, id))
	return i, notFound(err)
}

func (s *Store) IncidentEvents(ctx context.Context, wsID, incidentID string) ([]model.IncidentEvent, error) {
	rows, err := s.Pool.Query(ctx, `SELECT e.id, e.incident_id, e.at, e.actor_type, e.actor_user_id, u.name, e.type, e.visibility, e.body, e.data, e.check_run_id
		FROM incident_events e LEFT JOIN users u ON u.id = e.actor_user_id
		WHERE e.workspace_id = $1 AND e.incident_id = $2 ORDER BY e.at, e.id`, wsID, incidentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.IncidentEvent, error) {
		var e model.IncidentEvent
		err := r.Scan(&e.ID, &e.IncidentID, &e.At, &e.ActorType, &e.ActorUserID, &e.ActorName, &e.Type, &e.Visibility, &e.Body, &e.Data, &e.CheckRunID)
		return e, err
	})
}

// IncidentChecks returns scheduled checks for the incident's monitor from
// shortly before the first failure until resolution (or now).
func (s *Store) IncidentChecks(ctx context.Context, wsID string, inc model.Incident, limit int) ([]model.CheckResult, error) {
	if inc.MonitorID == nil {
		return nil, nil
	}
	start := inc.OpenedAt
	if inc.FirstFailureAt != nil {
		start = *inc.FirstFailureAt
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+checkCols+` FROM check_results
		WHERE workspace_id = $1 AND monitor_id = $2 AND checked_at >= $3::timestamptz - interval '2 minutes'
		  AND ($4::timestamptz IS NULL OR checked_at <= $4::timestamptz + interval '1 minute')
		ORDER BY checked_at DESC LIMIT $5`, wsID, *inc.MonitorID, start, inc.ResolvedAt, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.CheckResult, error) { return scanCheck(r) })
}

type NotificationFilter struct {
	Status     string
	IncidentID string
	Limit      int
}

func (s *Store) Notifications(ctx context.Context, wsID string, f NotificationFilter) ([]model.Notification, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	args := []any{wsID}
	where := []string{"n.workspace_id = $1"}
	if f.Status != "" {
		args = append(args, f.Status)
		where = append(where, fmt.Sprintf("n.status = $%d", len(args)))
	}
	if f.IncidentID != "" {
		args = append(args, f.IncidentID)
		where = append(where, fmt.Sprintf("n.incident_id = $%d::uuid", len(args)))
	}
	args = append(args, f.Limit)
	rows, err := s.Pool.Query(ctx, `SELECT n.id, n.rule_id, r.name, n.channel_id, c.name, c.type, n.incident_id, i.number, n.event_type,
			n.dedupe_key, n.status, n.suppressed_reason, n.attempts, n.max_attempts, n.next_attempt_at, n.delivered_via,
			n.subject, n.body, n.payload, n.last_error, n.created_at, n.sent_at
		FROM notification_attempts n
		LEFT JOIN alert_rules r ON r.id = n.rule_id
		LEFT JOIN notification_channels c ON c.id = n.channel_id
		LEFT JOIN incidents i ON i.id = n.incident_id
		WHERE `+strings.Join(where, " AND ")+fmt.Sprintf(` ORDER BY n.created_at DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.Notification, error) {
		var n model.Notification
		err := r.Scan(&n.ID, &n.RuleID, &n.RuleName, &n.ChannelID, &n.ChannelName, &n.ChannelType, &n.IncidentID, &n.IncidentNumber,
			&n.EventType, &n.DedupeKey, &n.Status, &n.SuppressedReason, &n.Attempts, &n.MaxAttempts, &n.NextAttemptAt, &n.DeliveredVia,
			&n.Subject, &n.Body, &n.Payload, &n.LastError, &n.CreatedAt, &n.SentAt)
		return n, err
	})
}
