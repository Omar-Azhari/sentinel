// Package engine turns a completed check into durable state. ProcessResult
// is the single transaction at the heart of Sentinel:
//
//  1. fence the run (claim token)
//  2. insert the result (primary key = run id)
//  3. lock monitor state and apply the per-region state machine
//  4. update aggregates
//  5. open or auto-resolve the incident
//  6. write outbox notifications and activity events
//
// Because the run is fenced by its claim token and the result's primary key
// is the run id, a duplicate delivery or a worker that lost its lease cannot
// write a second result, double count a check or open a second incident.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/checker"
	"sentinel/internal/domain"
	"sentinel/internal/events"
	"sentinel/internal/notify"
	"sentinel/internal/platform/db"
)

var (
	// ErrLeaseLost means another worker now owns the run; nothing was written.
	ErrLeaseLost = errors.New("run lease lost or run already finished")
)

type Engine struct {
	Pool   *pgxpool.Pool
	Pub    events.Publisher
	AppURL string
}

// RunRef identifies the claimed run being completed.
type RunRef struct {
	ID          string
	WorkspaceID string
	MonitorID   string
	Region      string
	Trigger     string
	ScheduledAt time.Time
	ClaimToken  string
	WorkerID    string
}

// Outcome reports what the transaction did, for logs, metrics and tests.
type Outcome struct {
	Applied          bool
	StatusBefore     string
	StatusAfter      string
	OpenedIncidentID string
	ResolvedIncident string
	Events           []events.Event
}

type monitorRow struct {
	id, workspaceID, workspaceSlug, name, targetURL string
	serviceID, serviceName                          *string
	tier                                            int
	regions                                         []string
	failureThreshold, recoveryThreshold             int
	enabled                                         bool
}

// ProcessResult persists res for run in one transaction. It is safe to call
// more than once for the same run: only the current lease holder succeeds.
func (e *Engine) ProcessResult(ctx context.Context, run RunRef, res checker.Result) (Outcome, error) {
	var out Outcome
	err := db.InTx(ctx, e.Pool, func(tx pgx.Tx) error {
		out = Outcome{}
		// 1. Fence: only the holder of the current claim token may complete the run.
		tag, err := tx.Exec(ctx, `UPDATE scheduled_runs SET status = 'completed', finished_at = now(), lease_expires_at = NULL
			WHERE id = $1 AND claim_token = $2 AND status = 'running'`, run.ID, run.ClaimToken)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}

		// 2. Result row; the primary key is the run id.
		timing, _ := json.Marshal(res.Timing)
		var errCat, errDetail any
		if res.ErrorCategory != "" {
			errCat, errDetail = res.ErrorCategory, res.ErrorDetail
		}
		tag, err = tx.Exec(ctx, `INSERT INTO check_results (run_id, workspace_id, monitor_id, region, trigger, scheduled_at, checked_at,
				latency_ms, outcome, status_code, error_category, error_detail, timing, response_bytes, body_truncated, worker_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) ON CONFLICT (run_id) DO NOTHING`,
			run.ID, run.WorkspaceID, run.MonitorID, run.Region, run.Trigger, run.ScheduledAt, res.CheckedAt,
			res.LatencyMs, string(res.Outcome), res.StatusCode, errCat, errDetail, timing, res.ResponseBytes, res.BodyTruncated, run.WorkerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}

		out.Events = append(out.Events, events.Event{WorkspaceID: run.WorkspaceID, Kind: "check.completed", Ephemeral: true,
			At: res.CheckedAt, SubjectType: "monitor", SubjectID: run.MonitorID,
			Data: map[string]any{"run_id": run.ID, "outcome": res.Outcome, "region": run.Region, "trigger": run.Trigger}})

		// Manual checks are recorded and visible but never drive state,
		// uptime or incidents (see docs/adr/0003).
		if run.Trigger != "schedule" {
			return nil
		}
		return e.applyScheduled(ctx, tx, run, res, &out)
	})
	if err != nil {
		return Outcome{}, err
	}
	e.Pub.Publish(ctx, out.Events...)
	return out, nil
}

func (e *Engine) applyScheduled(ctx context.Context, tx pgx.Tx, run RunRef, res checker.Result, out *Outcome) error {
	// Lock order (always): monitor_state, monitor_region_state, incidents, workspaces.
	if _, err := tx.Exec(ctx, `INSERT INTO monitor_state (monitor_id, workspace_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		run.MonitorID, run.WorkspaceID); err != nil {
		return err
	}
	var prevStatus string
	var openIncident *string
	if err := tx.QueryRow(ctx, `SELECT status, open_incident_id FROM monitor_state WHERE monitor_id = $1 FOR UPDATE`,
		run.MonitorID).Scan(&prevStatus, &openIncident); err != nil {
		return err
	}
	out.StatusBefore = prevStatus

	m, err := loadMonitor(ctx, tx, run.MonitorID)
	if err != nil {
		return err
	}
	if !m.enabled {
		// Paused after the run was claimed: keep the result, skip the state machine.
		out.StatusAfter = prevStatus
		return nil
	}

	regions, err := loadRegions(ctx, tx, m)
	if err != nil {
		return err
	}
	th := domain.Thresholds{Failure: m.failureThreshold, Recovery: m.recoveryThreshold}
	idx := -1
	for i := range regions {
		if regions[i].Region == run.Region {
			idx = i
		}
	}
	if idx < 0 {
		// Region was removed from the monitor after scheduling; record only.
		out.StatusAfter = prevStatus
		return nil
	}
	next, applied := domain.ApplyResult(regions[idx], res.Outcome, run.ScheduledAt, th)
	if !applied {
		out.StatusAfter = prevStatus
		return nil // stale or out-of-order result: stored, not applied
	}
	out.Applied = true
	regions[idx] = next
	if _, err := tx.Exec(ctx, `UPDATE monitor_region_state SET status = $3, consecutive_failures = $4, consecutive_successes = $5,
			last_scheduled_at = $6, last_checked_at = $7, last_run_id = $8 WHERE monitor_id = $1 AND region = $2`,
		run.MonitorID, run.Region, string(next.Status), next.ConsecutiveFailures, next.ConsecutiveSuccesses,
		next.LastScheduledAt, res.CheckedAt, run.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE check_results SET applied = true WHERE run_id = $1`, run.ID); err != nil {
		return err
	}

	agg := domain.Aggregate(regions)
	out.StatusAfter = string(agg)
	var errCat any
	if res.ErrorCategory != "" {
		errCat = res.ErrorCategory
	}
	if _, err := tx.Exec(ctx, `UPDATE monitor_state SET status = $2,
			status_changed_at = CASE WHEN status <> $2 THEN now() ELSE status_changed_at END,
			last_check_at = $3, last_run_id = $4, last_outcome = $5, last_latency_ms = $6, last_status_code = $7,
			last_error_category = $8, updated_at = now() WHERE monitor_id = $1`,
		run.MonitorID, string(agg), res.CheckedAt, run.ID, string(res.Outcome), res.LatencyMs, res.StatusCode, errCat); err != nil {
		return err
	}

	if string(agg) != prevStatus {
		sev := map[domain.Status]string{domain.StatusDown: "critical", domain.StatusDegraded: "warning", domain.StatusUp: "positive"}[agg]
		if sev == "" {
			sev = "info"
		}
		ev := events.Event{WorkspaceID: run.WorkspaceID, Kind: "monitor.status_changed", Severity: sev,
			Summary:     fmt.Sprintf("%s is %s (was %s)", m.name, agg, prevStatus),
			SubjectType: "monitor", SubjectID: run.MonitorID,
			Data: map[string]any{"from": prevStatus, "to": agg, "run_id": run.ID}}
		if err := events.Record(ctx, tx, &ev); err != nil {
			return err
		}
		out.Events = append(out.Events, ev)
	}

	switch domain.DecideIncident(agg, openIncident != nil) {
	case domain.IncidentOpen:
		return e.openIncident(ctx, tx, m, run, res, regions, out)
	case domain.IncidentAutoResolve:
		return e.autoResolve(ctx, tx, m, *openIncident, regions, out)
	default:
		if openIncident != nil {
			return e.updateOpenIncident(ctx, tx, *openIncident, run, res, regions)
		}
	}
	return nil
}

func loadMonitor(ctx context.Context, tx pgx.Tx, id string) (monitorRow, error) {
	var m monitorRow
	err := tx.QueryRow(ctx, `SELECT m.id, m.workspace_id, w.slug, m.name, m.target_url, m.service_id, s.name, COALESCE(s.tier, 2),
			m.regions, m.failure_threshold, m.recovery_threshold, m.enabled AND m.deleted_at IS NULL
		FROM monitors m JOIN workspaces w ON w.id = m.workspace_id LEFT JOIN services s ON s.id = m.service_id WHERE m.id = $1`, id).
		Scan(&m.id, &m.workspaceID, &m.workspaceSlug, &m.name, &m.targetURL, &m.serviceID, &m.serviceName, &m.tier,
			&m.regions, &m.failureThreshold, &m.recoveryThreshold, &m.enabled)
	return m, err
}

func loadRegions(ctx context.Context, tx pgx.Tx, m monitorRow) ([]domain.RegionState, error) {
	for _, r := range m.regions {
		if _, err := tx.Exec(ctx, `INSERT INTO monitor_region_state (monitor_id, region) VALUES ($1, $2) ON CONFLICT DO NOTHING`, m.id, r); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT region, status, consecutive_failures, consecutive_successes, last_scheduled_at
		FROM monitor_region_state WHERE monitor_id = $1 AND region = ANY($2) ORDER BY region FOR UPDATE`, m.id, m.regions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.RegionState
	for rows.Next() {
		var r domain.RegionState
		var status string
		var last *time.Time
		if err := rows.Scan(&r.Region, &status, &r.ConsecutiveFailures, &r.ConsecutiveSuccesses, &last); err != nil {
			return nil, err
		}
		r.Status = domain.Status(status)
		if last != nil {
			r.LastScheduledAt = *last
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (e *Engine) openIncident(ctx context.Context, tx pgx.Tx, m monitorRow, run RunRef, res checker.Result, regions []domain.RegionState, out *Outcome) error {
	severity := domain.SeverityForTier(m.tier)
	title := incidentTitle(m.name, res)

	// The current failing streak in every region is the evidence: the streak
	// that crossed the threshold plus any shorter streaks in other regions.
	// first_failure_at is the earliest check in those streaks and
	// failure_count is the number of failed checks they contain, so later
	// counts (and the summary's window) include every failure of the episode.
	var triggerRuns []string
	var firstFailure *time.Time
	for _, rs := range regions {
		n := rs.ConsecutiveFailures
		if n <= 0 {
			continue
		}
		rows, err := tx.Query(ctx, `SELECT run_id, checked_at FROM check_results
			WHERE monitor_id = $1 AND region = $2 AND trigger = 'schedule' AND applied AND outcome = 'down'
			  AND scheduled_at <= $3 ORDER BY scheduled_at DESC LIMIT $4`, m.id, rs.Region, rs.LastScheduledAt, n)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				rows.Close()
				return err
			}
			triggerRuns = append(triggerRuns, id)
			if firstFailure == nil || at.Before(*firstFailure) {
				t := at
				firstFailure = &t
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}

	var number int
	if err := tx.QueryRow(ctx, `UPDATE workspaces SET incident_seq = incident_seq + 1 WHERE id = $1 RETURNING incident_seq`,
		m.workspaceID).Scan(&number); err != nil {
		return err
	}
	var incidentID string
	var openedAt time.Time
	err := tx.QueryRow(ctx, `INSERT INTO incidents (workspace_id, number, monitor_id, service_id, title, severity, status,
			recovery_state, opened_at, first_failure_at, last_failure_at, failure_count, trigger_run_id)
		VALUES ($1, $2, $3, $4, $5, $6, 'open', $7, now(), $8, $9, $10, $11)
		ON CONFLICT (monitor_id) WHERE status <> 'resolved' DO NOTHING
		RETURNING id, opened_at`,
		m.workspaceID, number, m.id, m.serviceID, title, string(severity), domain.RecoveryState(regions),
		firstFailure, res.CheckedAt, len(triggerRuns), run.ID).Scan(&incidentID, &openedAt)
	if db.IsNoRows(err) {
		// Another transaction opened it first (cannot happen while the
		// monitor_state lock is held, but the index makes it impossible anyway).
		return nil
	}
	if err != nil {
		return err
	}
	out.OpenedIncidentID = incidentID
	if _, err := tx.Exec(ctx, `UPDATE monitor_state SET open_incident_id = $2 WHERE monitor_id = $1`, m.id, incidentID); err != nil {
		return err
	}

	evidence := evidenceSummary(res)
	body := fmt.Sprintf("Opened after %d consecutive failed checks in %s. %s", len(triggerRuns), run.Region, evidence)
	if _, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, type, body, data, check_run_id)
		VALUES ($1, $2, 'system', 'opened', $3, $4, $5)`, incidentID, m.workspaceID, body,
		mustJSON(map[string]any{"trigger_run_ids": triggerRuns, "region": run.Region, "error_category": res.ErrorCategory,
			"status_code": res.StatusCode, "failure_threshold": m.failureThreshold}), run.ID); err != nil {
		return err
	}
	ev := events.Event{WorkspaceID: m.workspaceID, Kind: "incident.opened", Severity: "critical",
		Summary: fmt.Sprintf("INC-%d opened: %s", number, title), SubjectType: "incident", SubjectID: incidentID,
		Data: map[string]any{"number": number, "severity": severity, "monitor_id": m.id}}
	if err := events.Record(ctx, tx, &ev); err != nil {
		return err
	}
	out.Events = append(out.Events, ev)

	ref := notify.IncidentRef{ID: incidentID, WorkspaceID: m.workspaceID, WorkspaceSlug: m.workspaceSlug, Number: number,
		Title: title, Severity: string(severity), MonitorID: m.id, MonitorName: m.name, TargetURL: m.targetURL,
		OpenedAt: openedAt, ErrorSummary: evidence}
	if m.serviceID != nil {
		ref.ServiceID, ref.ServiceName = *m.serviceID, deref(m.serviceName)
	}
	_, _, err = notify.Enqueue(ctx, tx, ref, notify.EventOpened, e.AppURL)
	return err
}

func (e *Engine) autoResolve(ctx context.Context, tx pgx.Tx, m monitorRow, incidentID string, regions []domain.RegionState, out *Outcome) error {
	var number int
	var title, severity string
	var openedAt, resolvedAt time.Time
	err := tx.QueryRow(ctx, `UPDATE incidents SET status = 'resolved', resolved_at = now(), resolution = 'auto',
			recovery_state = 'recovered', updated_at = now()
		WHERE id = $1 AND status <> 'resolved' RETURNING number, title, severity, opened_at, resolved_at`, incidentID).
		Scan(&number, &title, &severity, &openedAt, &resolvedAt)
	if err != nil && !db.IsNoRows(err) {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE monitor_state SET open_incident_id = NULL WHERE monitor_id = $1`, m.id); err != nil {
		return err
	}
	if db.IsNoRows(err) {
		return nil
	}
	out.ResolvedIncident = incidentID
	body := fmt.Sprintf("Resolved automatically: %d consecutive successful checks in every affected region (recovery threshold %d).",
		m.recoveryThreshold, m.recoveryThreshold)
	if _, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, type, body, data)
		VALUES ($1, $2, 'system', 'resolved', $3, $4)`, incidentID, m.workspaceID, body,
		mustJSON(map[string]any{"resolution": "auto", "regions": regionSummary(regions)})); err != nil {
		return err
	}
	ev := events.Event{WorkspaceID: m.workspaceID, Kind: "incident.resolved", Severity: "positive",
		Summary:     fmt.Sprintf("INC-%d resolved automatically after %s", number, notify.HumanDuration(resolvedAt.Sub(openedAt))),
		SubjectType: "incident", SubjectID: incidentID, Data: map[string]any{"number": number, "resolution": "auto"}}
	if err := events.Record(ctx, tx, &ev); err != nil {
		return err
	}
	out.Events = append(out.Events, ev)
	ref := notify.IncidentRef{ID: incidentID, WorkspaceID: m.workspaceID, WorkspaceSlug: m.workspaceSlug, Number: number, Title: title,
		Severity: severity, MonitorID: m.id, MonitorName: m.name, TargetURL: m.targetURL, OpenedAt: openedAt,
		ResolvedAt: &resolvedAt, Resolution: "auto"}
	if m.serviceID != nil {
		ref.ServiceID, ref.ServiceName = *m.serviceID, deref(m.serviceName)
	}
	_, _, err = notify.Enqueue(ctx, tx, ref, notify.EventResolved, e.AppURL)
	return err
}

// updateOpenIncident tracks failure counts and the recovering/failing state
// while an incident remains open, adding one timeline entry per transition.
func (e *Engine) updateOpenIncident(ctx context.Context, tx pgx.Tx, incidentID string, run RunRef, res checker.Result, regions []domain.RegionState) error {
	recovery := domain.RecoveryState(regions)
	var prevRecovery string
	var failureInc int
	if res.Outcome == domain.OutcomeDown {
		failureInc = 1
	}
	err := tx.QueryRow(ctx, `SELECT recovery_state FROM incidents WHERE id = $1 AND status <> 'resolved' FOR UPDATE`, incidentID).Scan(&prevRecovery)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE incidents SET recovery_state = $2, failure_count = failure_count + $3,
			last_failure_at = CASE WHEN $3 > 0 THEN $4 ELSE last_failure_at END, updated_at = now() WHERE id = $1`,
		incidentID, recovery, failureInc, res.CheckedAt); err != nil {
		return err
	}
	if prevRecovery == recovery {
		return nil
	}
	var body, typ string
	switch recovery {
	case "recovering":
		typ, body = "recovery_detected", fmt.Sprintf("Successful check in %s; waiting for the recovery threshold before resolving.", run.Region)
	case "failing":
		typ, body = "check_failed", fmt.Sprintf("Recovery interrupted: check failed again in %s. %s", run.Region, evidenceSummary(res))
	default:
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, type, body, check_run_id, data)
		VALUES ($1, $2, 'system', $3, $4, $5, '{}')`, incidentID, run.WorkspaceID, typ, body, run.ID)
	return err
}

func incidentTitle(monitorName string, res checker.Result) string {
	switch res.ErrorCategory {
	case "http_status":
		if res.StatusCode != nil {
			return fmt.Sprintf("%s returning HTTP %d", monitorName, *res.StatusCode)
		}
	case "timeout":
		return monitorName + " timing out"
	case "connect":
		return monitorName + " refusing connections"
	case "dns":
		return monitorName + " failing DNS resolution"
	case "tls":
		return monitorName + " failing TLS verification"
	}
	return monitorName + " is down"
}

func evidenceSummary(res checker.Result) string {
	parts := []string{}
	if res.StatusCode != nil {
		parts = append(parts, fmt.Sprintf("HTTP %d", *res.StatusCode))
	}
	if res.ErrorCategory != "" {
		parts = append(parts, "category "+res.ErrorCategory)
	}
	if res.LatencyMs != nil {
		parts = append(parts, fmt.Sprintf("%d ms", *res.LatencyMs))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Last check: " + strings.Join(parts, ", ") + "."
}

func regionSummary(rs []domain.RegionState) []map[string]any {
	out := make([]map[string]any, len(rs))
	for i, r := range rs {
		out[i] = map[string]any{"region": r.Region, "status": r.Status, "consecutive_successes": r.ConsecutiveSuccesses}
	}
	return out
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
