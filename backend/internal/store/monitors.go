package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/model"
	"sentinel/internal/platform/db"
)

const monitorCols = `m.id, m.workspace_id, m.service_id, m.name, m.type, m.target_url, m.method, m.expected_status, m.interval_seconds,
	m.timeout_ms, m.degraded_threshold_ms, m.failure_threshold, m.recovery_threshold, m.regions, m.follow_redirects, m.config,
	m.enabled, m.paused_at, m.owner_user_id, m.next_run_at, m.created_at, m.updated_at, sec.header_name`

func scanMonitor(r pgx.Row, extra ...any) (model.Monitor, error) {
	var m model.Monitor
	var cfg []byte
	dest := []any{&m.ID, &m.WorkspaceID, &m.ServiceID, &m.Name, &m.Type, &m.TargetURL, &m.Method, &m.ExpectedStatus, &m.IntervalSeconds,
		&m.TimeoutMs, &m.DegradedThresholdMs, &m.FailureThreshold, &m.RecoveryThreshold, &m.Regions, &m.FollowRedirects, &cfg,
		&m.Enabled, &m.PausedAt, &m.OwnerUserID, &m.NextRunAt, &m.CreatedAt, &m.UpdatedAt, &m.AuthHeaderName}
	dest = append(dest, extra...)
	if err := r.Scan(dest...); err != nil {
		return m, err
	}
	_ = json.Unmarshal(cfg, &m.Config)
	return m, nil
}

// MonitorListItem is the row for the monitors table.
type MonitorListItem struct {
	model.Monitor
	ServiceName       *string     `json:"service_name"`
	Status            string      `json:"status"` // includes derived "paused"
	ConsecutiveFails  int         `json:"consecutive_failures"`
	LastCheckAt       *time.Time  `json:"last_check_at"`
	LastLatencyMs     *int        `json:"last_latency_ms"`
	LastStatusCode    *int        `json:"last_status_code"`
	LastErrorCategory *string     `json:"last_error_category"`
	OpenIncidentID    *string     `json:"open_incident_id"`
	P95Ms24h          *float64    `json:"p95_ms_24h"`
	Uptime24h         *float64    `json:"uptime_24h"`
	Checks24h         int         `json:"checks_24h"`
	Sparkline         []SparkCell `json:"sparkline"`
}

type SparkCell struct {
	Start    time.Time `json:"start"`
	P95Ms    *float64  `json:"p95_ms"`
	Checks   int       `json:"checks"`
	Down     int       `json:"down"`
	Degraded int       `json:"degraded"`
}

type MonitorFilter struct {
	Query     string
	Status    string
	ServiceID string
	Sort      string
	Desc      bool
	Page      int
	PageSize  int
}

var monitorSorts = map[string]string{
	"name":       "lower(name)",
	"status":     "CASE display_status WHEN 'down' THEN 0 WHEN 'degraded' THEN 1 WHEN 'unknown' THEN 2 WHEN 'up' THEN 3 ELSE 4 END",
	"p95":        "p95",
	"uptime":     "uptime",
	"last_check": "last_check_at",
	"interval":   "interval_seconds",
}

func (s *Store) ListMonitors(ctx context.Context, wsID string, f MonitorFilter) ([]MonitorListItem, int, error) {
	if f.PageSize <= 0 || f.PageSize > 100 {
		f.PageSize = 25
	}
	if f.Page < 1 {
		f.Page = 1
	}
	order, ok := monitorSorts[f.Sort]
	if !ok {
		order = monitorSorts["status"]
	}
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}
	args := []any{wsID}
	where := []string{"m.workspace_id = $1", "m.deleted_at IS NULL"}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+strings.ReplaceAll(strings.ReplaceAll(q, `\`, `\\`), "%", `\%`)+"%")
		where = append(where, fmt.Sprintf("(m.name ILIKE $%d OR m.target_url ILIKE $%d OR s.name ILIKE $%d)", len(args), len(args), len(args)))
	}
	if f.ServiceID != "" {
		args = append(args, f.ServiceID)
		where = append(where, fmt.Sprintf("m.service_id = $%d::uuid", len(args)))
	}
	statusFilter := ""
	if f.Status != "" {
		args = append(args, f.Status)
		statusFilter = fmt.Sprintf("WHERE display_status = $%d", len(args))
	}
	args = append(args, f.PageSize, (f.Page-1)*f.PageSize)
	limitIdx := len(args) - 1

	q := `WITH base AS (
		SELECT ` + monitorCols + `, s.name AS service_name,
			CASE WHEN NOT m.enabled THEN 'paused' ELSE COALESCE(st.status, 'unknown') END AS display_status,
			COALESCE((SELECT max(rs.consecutive_failures) FROM monitor_region_state rs WHERE rs.monitor_id = m.id AND rs.region = ANY(m.regions)), 0) AS fails,
			st.last_check_at, st.last_latency_ms, st.last_status_code, st.last_error_category, st.open_incident_id,
			agg.p95, CASE WHEN agg.total > 0 THEN agg.good::float8 / agg.total * 100 END AS uptime, COALESCE(agg.total, 0) AS total
		FROM monitors m
		LEFT JOIN monitor_secrets sec ON sec.monitor_id = m.id
		LEFT JOIN services s ON s.id = m.service_id
		LEFT JOIN monitor_state st ON st.monitor_id = m.id
		LEFT JOIN LATERAL (
			SELECT percentile_cont(0.95) WITHIN GROUP (ORDER BY c.latency_ms) AS p95,
				count(*) FILTER (WHERE c.outcome <> 'down') AS good, count(*) AS total
			FROM check_results c
			WHERE c.monitor_id = m.id AND c.trigger IN ('schedule', 'seed') AND c.checked_at > now() - interval '24 hours'
		) agg ON true
		WHERE ` + strings.Join(where, " AND ") + `
	)
	SELECT *, count(*) OVER () FROM base ` + statusFilter + `
	ORDER BY ` + order + ` ` + dir + ` NULLS LAST, lower(name) ASC
	LIMIT $` + fmt.Sprint(limitIdx) + ` OFFSET $` + fmt.Sprint(limitIdx+1)

	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var items []MonitorListItem
	total := 0
	for rows.Next() {
		var it MonitorListItem
		m, err := scanMonitor(rows, &it.ServiceName, &it.Status, &it.ConsecutiveFails, &it.LastCheckAt, &it.LastLatencyMs,
			&it.LastStatusCode, &it.LastErrorCategory, &it.OpenIncidentID, &it.P95Ms24h, &it.Uptime24h, &it.Checks24h, &total)
		if err != nil {
			return nil, 0, err
		}
		it.Monitor = m
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(items) > 0 {
		if err := s.fillSparklines(ctx, items); err != nil {
			return nil, 0, err
		}
	}
	return items, total, nil
}

func (s *Store) fillSparklines(ctx context.Context, items []MonitorListItem) error {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	now := time.Now().UTC()
	origin := now.Truncate(time.Hour).Add(-23 * time.Hour)
	rows, err := s.Pool.Query(ctx, `SELECT monitor_id, date_bin('1 hour', checked_at, $2) AS b,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms), count(*)::int,
			count(*) FILTER (WHERE outcome = 'down')::int, count(*) FILTER (WHERE outcome = 'degraded')::int
		FROM check_results WHERE monitor_id = ANY($1::uuid[]) AND trigger IN ('schedule', 'seed') AND checked_at >= $2
		GROUP BY 1, 2`, ids, origin)
	if err != nil {
		return err
	}
	defer rows.Close()
	byMonitor := map[string]map[time.Time]SparkCell{}
	for rows.Next() {
		var id string
		var c SparkCell
		if err := rows.Scan(&id, &c.Start, &c.P95Ms, &c.Checks, &c.Down, &c.Degraded); err != nil {
			return err
		}
		if byMonitor[id] == nil {
			byMonitor[id] = map[time.Time]SparkCell{}
		}
		byMonitor[id][c.Start.UTC()] = c
	}
	for i := range items {
		cells := make([]SparkCell, 24)
		for h := 0; h < 24; h++ {
			start := origin.Add(time.Duration(h) * time.Hour)
			if c, ok := byMonitor[items[i].ID][start]; ok {
				cells[h] = c
			} else {
				cells[h] = SparkCell{Start: start}
			}
		}
		items[i].Sparkline = cells
	}
	return rows.Err()
}

func (s *Store) Monitor(ctx context.Context, wsID, id string) (model.Monitor, error) {
	m, err := scanMonitor(s.Pool.QueryRow(ctx, `SELECT `+monitorCols+` FROM monitors m LEFT JOIN monitor_secrets sec ON sec.monitor_id = m.id
		WHERE m.workspace_id = $1 AND m.id = $2 AND m.deleted_at IS NULL`, wsID, id))
	return m, notFound(err)
}

func (s *Store) MonitorForUpdate(ctx context.Context, tx pgx.Tx, wsID, id string) (model.Monitor, error) {
	m, err := scanMonitor(tx.QueryRow(ctx, `SELECT `+monitorCols+` FROM monitors m LEFT JOIN monitor_secrets sec ON sec.monitor_id = m.id
		WHERE m.workspace_id = $1 AND m.id = $2 AND m.deleted_at IS NULL FOR UPDATE OF m`, wsID, id))
	return m, notFound(err)
}

func (s *Store) MonitorState(ctx context.Context, monitorID string) (model.MonitorState, []model.RegionState, error) {
	var st model.MonitorState
	err := s.Pool.QueryRow(ctx, `SELECT status, status_changed_at, last_check_at, last_run_id, last_outcome, last_latency_ms,
		last_status_code, last_error_category, open_incident_id FROM monitor_state WHERE monitor_id = $1`, monitorID).
		Scan(&st.Status, &st.StatusChangedAt, &st.LastCheckAt, &st.LastRunID, &st.LastOutcome, &st.LastLatencyMs,
			&st.LastStatusCode, &st.LastErrorCategory, &st.OpenIncidentID)
	if db.IsNoRows(err) {
		st.Status = "unknown"
	} else if err != nil {
		return st, nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT rs.region, rs.status, rs.consecutive_failures, rs.consecutive_successes, rs.last_scheduled_at, rs.last_checked_at
		FROM monitor_region_state rs JOIN monitors m ON m.id = rs.monitor_id
		WHERE rs.monitor_id = $1 AND rs.region = ANY(m.regions) ORDER BY rs.region`, monitorID)
	if err != nil {
		return st, nil, err
	}
	regions, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.RegionState, error) {
		var x model.RegionState
		err := r.Scan(&x.Region, &x.Status, &x.ConsecutiveFailures, &x.ConsecutiveSuccesses, &x.LastScheduledAt, &x.LastCheckedAt)
		return x, err
	})
	return st, regions, err
}

func (s *Store) CountMonitors(ctx context.Context, q db.Querier, wsID string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM monitors WHERE workspace_id = $1 AND deleted_at IS NULL`, wsID).Scan(&n)
	return n, err
}

func (s *Store) ServiceInWorkspace(ctx context.Context, q db.Querier, wsID, serviceID string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE workspace_id = $1 AND id = $2)`, wsID, serviceID).Scan(&ok)
	return ok, err
}

// InsertMonitor writes a new monitor; next_run_at = now so it is checked promptly.
func (s *Store) InsertMonitor(ctx context.Context, tx pgx.Tx, m model.Monitor, createdBy string) (string, error) {
	cfg, _ := json.Marshal(m.Config)
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO monitors (workspace_id, service_id, name, type, target_url, method, expected_status, interval_seconds,
			timeout_ms, degraded_threshold_ms, failure_threshold, recovery_threshold, regions, follow_redirects, config, enabled,
			paused_at, owner_user_id, next_run_at, created_by)
		VALUES ($1,$2,$3,'http',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15, CASE WHEN $15 THEN NULL ELSE now() END, $16, now(), $17)
		RETURNING id`,
		m.WorkspaceID, m.ServiceID, m.Name, m.TargetURL, m.Method, m.ExpectedStatus, m.IntervalSeconds, m.TimeoutMs,
		m.DegradedThresholdMs, m.FailureThreshold, m.RecoveryThreshold, m.Regions, m.FollowRedirects, cfg, m.Enabled,
		m.OwnerUserID, createdBy).Scan(&id)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO monitor_state (monitor_id, workspace_id) VALUES ($1, $2)`, id, m.WorkspaceID)
	return id, err
}

func (s *Store) UpdateMonitor(ctx context.Context, tx pgx.Tx, m model.Monitor) error {
	cfg, _ := json.Marshal(m.Config)
	_, err := tx.Exec(ctx, `UPDATE monitors SET service_id = $3, name = $4, target_url = $5, method = $6, expected_status = $7,
			interval_seconds = $8, timeout_ms = $9, degraded_threshold_ms = $10, failure_threshold = $11, recovery_threshold = $12,
			regions = $13, follow_redirects = $14, config = $15, owner_user_id = $16, updated_at = now(),
			next_run_at = CASE WHEN interval_seconds <> $8 THEN now() ELSE next_run_at END
		WHERE workspace_id = $1 AND id = $2`,
		m.WorkspaceID, m.ID, m.ServiceID, m.Name, m.TargetURL, m.Method, m.ExpectedStatus, m.IntervalSeconds, m.TimeoutMs,
		m.DegradedThresholdMs, m.FailureThreshold, m.RecoveryThreshold, m.Regions, m.FollowRedirects, cfg, m.OwnerUserID)
	return err
}

func (s *Store) UpsertMonitorSecret(ctx context.Context, tx pgx.Tx, wsID, monitorID, name string, enc []byte) error {
	_, err := tx.Exec(ctx, `INSERT INTO monitor_secrets (monitor_id, workspace_id, header_name, header_value_enc) VALUES ($1, $2, $3, $4)
		ON CONFLICT (monitor_id) DO UPDATE SET header_name = EXCLUDED.header_name, header_value_enc = EXCLUDED.header_value_enc, updated_at = now()`,
		monitorID, wsID, name, enc)
	return err
}

func (s *Store) DeleteMonitorSecret(ctx context.Context, tx pgx.Tx, monitorID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM monitor_secrets WHERE monitor_id = $1`, monitorID)
	return err
}

// SetEnabled pauses or resumes monitors. Resuming schedules an immediate
// check; pausing abandons queued scheduled runs so they are not executed.
func (s *Store) SetEnabled(ctx context.Context, tx pgx.Tx, wsID string, ids []string, enabled bool) ([]string, error) {
	rows, err := tx.Query(ctx, `UPDATE monitors SET enabled = $3, updated_at = now(),
			paused_at = CASE WHEN $3 THEN NULL ELSE now() END,
			next_run_at = CASE WHEN $3 THEN now() ELSE next_run_at END
		WHERE workspace_id = $1 AND id = ANY($2::uuid[]) AND deleted_at IS NULL AND enabled <> $3 RETURNING id`, wsID, ids, enabled)
	if err != nil {
		return nil, err
	}
	changed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if !enabled && len(changed) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE scheduled_runs SET status = 'abandoned', finished_at = now(), last_error = 'monitor paused'
			WHERE monitor_id = ANY($1::uuid[]) AND status = 'queued' AND trigger = 'schedule'`, changed); err != nil {
			return nil, err
		}
	}
	return changed, nil
}

func (s *Store) SoftDeleteMonitor(ctx context.Context, tx pgx.Tx, wsID, id string) error {
	tag, err := tx.Exec(ctx, `UPDATE monitors SET deleted_at = now(), enabled = false, updated_at = now()
		WHERE workspace_id = $1 AND id = $2 AND deleted_at IS NULL`, wsID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	_, err = tx.Exec(ctx, `UPDATE scheduled_runs SET status = 'abandoned', finished_at = now(), last_error = 'monitor deleted'
		WHERE monitor_id = $1 AND status = 'queued'`, id)
	return err
}

// Runs and checks -----------------------------------------------------------

func (s *Store) CreateManualRun(ctx context.Context, wsID, monitorID, region string) (model.Run, bool, error) {
	var r model.Run
	err := s.Pool.QueryRow(ctx, `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at)
		VALUES ($1, $2, $3, 'manual', now()) ON CONFLICT DO NOTHING
		RETURNING id, workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, max_attempts`, wsID, monitorID, region).
		Scan(&r.ID, &r.WorkspaceID, &r.MonitorID, &r.Region, &r.Trigger, &r.ScheduledAt, &r.Status, &r.Attempts, &r.MaxAttempts)
	if db.IsNoRows(err) {
		// One manual run already active for this monitor: return it (idempotent "run now").
		err = s.Pool.QueryRow(ctx, `SELECT id, workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, max_attempts
			FROM scheduled_runs WHERE monitor_id = $1 AND region = $2 AND trigger = 'manual' AND status IN ('queued', 'running')`, monitorID, region).
			Scan(&r.ID, &r.WorkspaceID, &r.MonitorID, &r.Region, &r.Trigger, &r.ScheduledAt, &r.Status, &r.Attempts, &r.MaxAttempts)
		return r, false, err
	}
	return r, true, err
}

func (s *Store) MarkEnqueued(ctx context.Context, runID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE scheduled_runs SET enqueued_at = now() WHERE id = $1`, runID)
	return err
}

func (s *Store) Run(ctx context.Context, wsID, runID string) (model.Run, *model.CheckResult, error) {
	var r model.Run
	err := s.Pool.QueryRow(ctx, `SELECT id, workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, max_attempts,
		claimed_by, lease_expires_at, enqueued_at, started_at, finished_at, last_error FROM scheduled_runs WHERE workspace_id = $1 AND id = $2`,
		wsID, runID).Scan(&r.ID, &r.WorkspaceID, &r.MonitorID, &r.Region, &r.Trigger, &r.ScheduledAt, &r.Status, &r.Attempts, &r.MaxAttempts,
		&r.ClaimedBy, &r.LeaseExpiresAt, &r.EnqueuedAt, &r.StartedAt, &r.FinishedAt, &r.LastError)
	if err != nil {
		return r, nil, notFound(err)
	}
	res, err := scanCheck(s.Pool.QueryRow(ctx, `SELECT `+checkCols+` FROM check_results WHERE run_id = $1`, runID))
	if db.IsNoRows(err) {
		return r, nil, nil
	}
	if err != nil {
		return r, nil, err
	}
	return r, &res, nil
}

const checkCols = `run_id, monitor_id, region, trigger, scheduled_at, checked_at, latency_ms, outcome, status_code, error_category,
	error_detail, timing, response_bytes, body_truncated, applied, synthetic, worker_id`

func scanCheck(r pgx.Row) (model.CheckResult, error) {
	var c model.CheckResult
	err := r.Scan(&c.RunID, &c.MonitorID, &c.Region, &c.Trigger, &c.ScheduledAt, &c.CheckedAt, &c.LatencyMs, &c.Outcome, &c.StatusCode,
		&c.ErrorCategory, &c.ErrorDetail, &c.Timing, &c.ResponseBytes, &c.BodyTruncated, &c.Applied, &c.Synthetic, &c.WorkerID)
	return c, err
}

type CheckFilter struct {
	Outcome string
	Region  string
	Trigger string
	Before  *time.Time
	From    *time.Time
	To      *time.Time
	Limit   int
}

func (s *Store) Checks(ctx context.Context, wsID, monitorID string, f CheckFilter) ([]model.CheckResult, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	args := []any{wsID, monitorID}
	where := []string{"workspace_id = $1", "monitor_id = $2"}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.Outcome != "" {
		add("outcome = $%d", f.Outcome)
	}
	if f.Region != "" {
		add("region = $%d", f.Region)
	}
	if f.Trigger != "" {
		add("trigger = $%d", f.Trigger)
	}
	if f.Before != nil {
		add("checked_at < $%d", *f.Before)
	}
	if f.From != nil {
		add("checked_at >= $%d", *f.From)
	}
	if f.To != nil {
		add("checked_at <= $%d", *f.To)
	}
	args = append(args, f.Limit)
	rows, err := s.Pool.Query(ctx, `SELECT `+checkCols+` FROM check_results WHERE `+strings.Join(where, " AND ")+
		fmt.Sprintf(` ORDER BY checked_at DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.CheckResult, error) { return scanCheck(r) })
}
