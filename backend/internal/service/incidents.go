package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/domain"
	"sentinel/internal/events"
	"sentinel/internal/model"
	"sentinel/internal/notify"
	"sentinel/internal/platform/db"
)

type IncidentService struct{ *Deps }

type lockedIncident struct {
	model.Incident
	workspaceSlug, monitorName, targetURL string
}

func (s *IncidentService) lock(ctx context.Context, tx pgx.Tx, actor Actor, id string) (lockedIncident, error) {
	var li lockedIncident
	// Take the row lock first, then read the joined view.
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM incidents WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, actor.WorkspaceID, id).Scan(&status); err != nil {
		if db.IsNoRows(err) {
			return li, ErrNotFound
		}
		return li, err
	}
	inc, err := s.Store.Incident(ctx, tx, actor.WorkspaceID, id)
	if err != nil {
		return li, err
	}
	li.Incident = inc
	li.workspaceSlug = actor.WorkspaceSlug
	if inc.MonitorID != nil {
		_ = tx.QueryRow(ctx, `SELECT name, target_url FROM monitors WHERE id = $1`, *inc.MonitorID).Scan(&li.monitorName, &li.targetURL)
	}
	return li, nil
}

func (li lockedIncident) ref(actorName string) notify.IncidentRef {
	r := notify.IncidentRef{ID: li.ID, WorkspaceID: li.WorkspaceID, WorkspaceSlug: li.workspaceSlug, Number: li.Number, Title: li.Title,
		Severity: li.Severity, MonitorName: li.monitorName, TargetURL: li.targetURL, OpenedAt: li.OpenedAt, ResolvedAt: li.ResolvedAt,
		ActorName: actorName}
	if li.MonitorID != nil {
		r.MonitorID = *li.MonitorID
	}
	if li.ServiceID != nil {
		r.ServiceID = *li.ServiceID
	}
	if li.ServiceName != nil {
		r.ServiceName = *li.ServiceName
	}
	if li.Resolution != nil {
		r.Resolution = *li.Resolution
	}
	return r
}

func transitionErr(err error, cmd domain.IncidentCommand, status string) error {
	if errors.Is(err, domain.ErrInvalidTransition) {
		return conflict("Cannot %s an incident that is %s.", cmd, status)
	}
	return err
}

func insertEvent(ctx context.Context, tx pgx.Tx, incID, wsID, userID, typ, body string, data map[string]any) error {
	b, _ := json.Marshal(data)
	if data == nil {
		b = []byte("{}")
	}
	_, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, actor_user_id, type, visibility, body, data)
		VALUES ($1, $2, 'user', $3, $4, 'internal', $5, $6)`, incID, wsID, userID, typ, body, b)
	return err
}

// Acknowledge is idempotent: acknowledging twice returns the incident unchanged.
// An unassigned incident is assigned to whoever acknowledges it.
func (s *IncidentService) Acknowledge(ctx context.Context, actor Actor, id string) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		li, err := s.lock(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if err := domain.CheckCommand(domain.IncidentStatus(li.Status), domain.CmdAcknowledge); err != nil {
			if errors.Is(err, domain.ErrNoop) {
				return nil
			}
			return transitionErr(err, domain.CmdAcknowledge, li.Status)
		}
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'acknowledged', acknowledged_at = now(), acknowledged_by = $2,
			assignee_user_id = COALESCE(assignee_user_id, $2), updated_at = now() WHERE id = $1`, id, actor.UserID); err != nil {
			return err
		}
		body := actor.Name + " acknowledged the incident."
		if li.AssigneeUserID == nil {
			body = actor.Name + " acknowledged the incident and took ownership."
		}
		if err := insertEvent(ctx, tx, id, actor.WorkspaceID, actor.UserID, "acknowledged", body, nil); err != nil {
			return err
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "incident.acknowledged", Severity: "warning", SubjectType: "incident",
			SubjectID: id, Summary: fmt.Sprintf("INC-%d acknowledged by %s", li.Number, actor.Name)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		if _, _, err := notify.Enqueue(ctx, tx, li.ref(actor.Name), notify.EventAcknowledged, s.AppURL); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("incident.acknowledge", "incident", id, nil))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

func (s *IncidentService) Assign(ctx context.Context, actor Actor, id string, userID *string) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		li, err := s.lock(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if err := domain.CheckCommand(domain.IncidentStatus(li.Status), domain.CmdAssign); err != nil {
			return transitionErr(err, domain.CmdAssign, li.Status)
		}
		body := actor.Name + " unassigned the incident."
		if userID != nil {
			role, err := s.Store.MemberRole(ctx, tx, actor.WorkspaceID, *userID)
			if err != nil || !role.AtLeast(model.RoleEngineer) {
				return &ValidationError{Fields: map[string]string{"user_id": "Assignee must be an owner or engineer in this workspace."}}
			}
			var name string
			_ = tx.QueryRow(ctx, `SELECT name FROM users WHERE id = $1`, *userID).Scan(&name)
			body = fmt.Sprintf("%s assigned the incident to %s.", actor.Name, name)
		}
		if _, err := tx.Exec(ctx, `UPDATE incidents SET assignee_user_id = $2, updated_at = now() WHERE id = $1`, id, userID); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, id, actor.WorkspaceID, actor.UserID, "assigned", body, map[string]any{"assignee_user_id": userID}); err != nil {
			return err
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "incident.updated", Severity: "info", SubjectType: "incident", SubjectID: id,
			Summary: fmt.Sprintf("INC-%d: %s", li.Number, body)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("incident.assign", "incident", id, map[string]any{"assignee_user_id": userID}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

// AddNote records an internal note. Notes are never shown on status pages.
func (s *IncidentService) AddNote(ctx context.Context, actor Actor, id, body string) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	body = strings.TrimSpace(body)
	if body == "" || len(body) > 4000 {
		return &ValidationError{Fields: map[string]string{"body": "Note must be 1–4000 characters."}}
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		li, err := s.lock(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, id, actor.WorkspaceID, actor.UserID, "note", body, nil); err != nil {
			return err
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "incident.note_added", Severity: "info", SubjectType: "incident", SubjectID: id,
			Summary: fmt.Sprintf("%s added an internal note to INC-%d", actor.Name, li.Number)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("incident.note", "incident", id, nil))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

func (s *IncidentService) SetSeverity(ctx context.Context, actor Actor, id, severity string) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	if !domain.ValidSeverity(severity) {
		return &ValidationError{Fields: map[string]string{"severity": "Severity must be sev1, sev2 or sev3."}}
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		li, err := s.lock(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if err := domain.CheckCommand(domain.IncidentStatus(li.Status), domain.CmdSeverity); err != nil {
			return transitionErr(err, domain.CmdSeverity, li.Status)
		}
		if li.Severity == severity {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE incidents SET severity = $2, updated_at = now() WHERE id = $1`, id, severity); err != nil {
			return err
		}
		body := fmt.Sprintf("%s changed severity from %s to %s.", actor.Name, strings.ToUpper(li.Severity), strings.ToUpper(severity))
		if err := insertEvent(ctx, tx, id, actor.WorkspaceID, actor.UserID, "severity_changed", body,
			map[string]any{"from": li.Severity, "to": severity}); err != nil {
			return err
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "incident.updated", Severity: "info", SubjectType: "incident", SubjectID: id,
			Summary: fmt.Sprintf("INC-%d: %s", li.Number, body)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("incident.severity", "incident", id, map[string]any{"from": li.Severity, "to": severity}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

// ResolveResult tells the UI whether the monitor was still failing.
type ResolveResult struct {
	DuringOngoingFailure bool `json:"during_ongoing_failure"`
	FailureThreshold     int  `json:"failure_threshold"`
}

// Resolve closes an incident manually. If the monitor is still confirmed
// down, the documented manual-resolution rule applies (domain.ResetAfterManualResolve):
// failure counters restart and a new incident opens only after
// failure_threshold new consecutive failures.
func (s *IncidentService) Resolve(ctx context.Context, actor Actor, id, note string) (ResolveResult, error) {
	var res ResolveResult
	if err := actor.require(model.RoleEngineer); err != nil {
		return res, err
	}
	note = strings.TrimSpace(note)
	if len(note) > 4000 {
		return res, &ValidationError{Fields: map[string]string{"note": "Note must be at most 4000 characters."}}
	}
	inc, err := s.Store.Incident(ctx, nil, actor.WorkspaceID, id)
	if err != nil {
		return res, err
	}
	var ev *events.Event
	err = s.tx(ctx, func(tx pgx.Tx) error {
		// Lock order matches the engine: monitor_state before incidents.
		var stateStatus string
		var openID *string
		var failureThreshold int
		if inc.MonitorID != nil {
			err := tx.QueryRow(ctx, `SELECT st.status, st.open_incident_id, m.failure_threshold FROM monitor_state st
				JOIN monitors m ON m.id = st.monitor_id WHERE st.monitor_id = $1 FOR UPDATE OF st`, *inc.MonitorID).Scan(&stateStatus, &openID, &failureThreshold)
			if err != nil && !db.IsNoRows(err) {
				return err
			}
		}
		li, err := s.lock(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if err := domain.CheckCommand(domain.IncidentStatus(li.Status), domain.CmdResolve); err != nil {
			return transitionErr(err, domain.CmdResolve, li.Status)
		}
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'resolved', resolved_at = now(), resolved_by = $2, resolution = 'manual',
			updated_at = now() WHERE id = $1`, id, actor.UserID); err != nil {
			return err
		}
		res.FailureThreshold = failureThreshold
		body := actor.Name + " resolved the incident."
		if openID != nil && *openID == id {
			res.DuringOngoingFailure = stateStatus == string(domain.StatusDown)
			if err := s.resetMonitorAfterManualResolve(ctx, tx, *inc.MonitorID); err != nil {
				return err
			}
			if res.DuringOngoingFailure {
				body = fmt.Sprintf("%s resolved the incident while checks were still failing. Failure counters were reset; "+
					"a new incident opens after %d new consecutive failed checks.", actor.Name, failureThreshold)
			}
		}
		if note != "" {
			if err := insertEvent(ctx, tx, id, actor.WorkspaceID, actor.UserID, "note", note, nil); err != nil {
				return err
			}
		}
		if err := insertEvent(ctx, tx, id, actor.WorkspaceID, actor.UserID, "resolved", body,
			map[string]any{"resolution": "manual", "during_ongoing_failure": res.DuringOngoingFailure}); err != nil {
			return err
		}
		now := time.Now().UTC()
		li.ResolvedAt = &now
		manual := "manual"
		li.Resolution = &manual
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "incident.resolved", Severity: "positive", SubjectType: "incident", SubjectID: id,
			Summary: fmt.Sprintf("INC-%d resolved manually by %s", li.Number, actor.Name)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		if _, _, err := notify.Enqueue(ctx, tx, li.ref(actor.Name), notify.EventResolved, s.AppURL); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("incident.resolve", "incident", id, map[string]any{"during_ongoing_failure": res.DuringOngoingFailure}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return res, err
}

func (s *IncidentService) resetMonitorAfterManualResolve(ctx context.Context, tx pgx.Tx, monitorID string) error {
	rows, err := tx.Query(ctx, `SELECT rs.region, rs.status, rs.consecutive_failures, rs.consecutive_successes, rs.last_scheduled_at
		FROM monitor_region_state rs JOIN monitors m ON m.id = rs.monitor_id
		WHERE rs.monitor_id = $1 AND rs.region = ANY(m.regions) FOR UPDATE OF rs`, monitorID)
	if err != nil {
		return err
	}
	var regions []domain.RegionState
	for rows.Next() {
		var r domain.RegionState
		var st string
		var last *time.Time
		if err := rows.Scan(&r.Region, &st, &r.ConsecutiveFailures, &r.ConsecutiveSuccesses, &last); err != nil {
			rows.Close()
			return err
		}
		r.Status = domain.Status(st)
		if last != nil {
			r.LastScheduledAt = *last
		}
		regions = append(regions, r)
	}
	rows.Close()
	reset := domain.ResetAfterManualResolve(regions)
	for _, r := range reset {
		if _, err := tx.Exec(ctx, `UPDATE monitor_region_state SET status = $3, consecutive_failures = 0, consecutive_successes = 0
			WHERE monitor_id = $1 AND region = $2`, monitorID, r.Region, string(r.Status)); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE monitor_state SET open_incident_id = NULL, status = $2,
		status_changed_at = CASE WHEN status <> $2 THEN now() ELSE status_changed_at END, updated_at = now() WHERE monitor_id = $1`,
		monitorID, string(domain.Aggregate(reset)))
	return err
}
