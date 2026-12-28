package service

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/events"
	"sentinel/internal/model"
	"sentinel/internal/netguard"
	"sentinel/internal/platform/db"
)

// MonitorInput is used for create (all required fields set) and patch (nil = unchanged).
type MonitorInput struct {
	Name                *string           `json:"name"`
	ServiceID           *string           `json:"service_id"`
	TargetURL           *string           `json:"target_url"`
	Method              *string           `json:"method"`
	ExpectedStatus      []int             `json:"expected_status"`
	IntervalSeconds     *int              `json:"interval_seconds"`
	TimeoutMs           *int              `json:"timeout_ms"`
	DegradedThresholdMs *int              `json:"degraded_threshold_ms"`
	FailureThreshold    *int              `json:"failure_threshold"`
	RecoveryThreshold   *int              `json:"recovery_threshold"`
	Regions             []string          `json:"regions"`
	FollowRedirects     *bool             `json:"follow_redirects"`
	Headers             map[string]string `json:"headers"`
	Enabled             *bool             `json:"enabled"`
	OwnerUserID         *string           `json:"owner_user_id"`
	AuthHeaderName      *string           `json:"auth_header_name"`
	AuthHeaderValue     *string           `json:"auth_header_value"`
	ClearAuthHeader     bool              `json:"clear_auth_header"`
}

var headerNameRe = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,64}$`)

var forbiddenHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Cookie",
	"Authorization", "Proxy-Authorization", "Te", "Trailer", "Keep-Alive"}

type MonitorService struct{ *Deps }

func (s *MonitorService) defaults() model.Monitor {
	return model.Monitor{Method: "GET", ExpectedStatus: []int{200}, IntervalSeconds: 60, TimeoutMs: 5000, DegradedThresholdMs: 1000,
		FailureThreshold: 3, RecoveryThreshold: 2, Regions: []string{s.Regions[0]}, FollowRedirects: true, Enabled: true, Type: "http"}
}

// apply merges input into m and validates the result, including the SSRF
// policy (static + DNS) for the target URL.
func (s *MonitorService) apply(ctx context.Context, q db.Querier, actor Actor, m *model.Monitor, in MonitorInput, creating bool) error {
	ve := &ValidationError{}
	if in.Name != nil {
		m.Name = strings.TrimSpace(*in.Name)
	}
	if creating && in.Name == nil || len(m.Name) == 0 || len(m.Name) > 120 {
		ve.add("name", "Name is required (1–120 characters).")
	}
	if in.ServiceID != nil {
		if *in.ServiceID == "" {
			m.ServiceID = nil
		} else {
			ok, err := s.Store.ServiceInWorkspace(ctx, q, actor.WorkspaceID, *in.ServiceID)
			if err != nil || !ok {
				ve.add("service_id", "Service not found in this workspace.")
			} else {
				id := *in.ServiceID
				m.ServiceID = &id
			}
		}
	}
	if in.TargetURL != nil {
		m.TargetURL = strings.TrimSpace(*in.TargetURL)
	}
	if creating && in.TargetURL == nil {
		ve.add("target_url", "Target URL is required.")
	} else if in.TargetURL != nil || creating {
		u, err := s.Policy.ValidateURL(m.TargetURL)
		if err == nil {
			err = s.Policy.CheckResolved(ctx, u)
		}
		switch {
		case errors.Is(err, netguard.ErrBlockedDestination):
			ve.add("target_url", "This destination is not allowed: private, loopback, link-local and cloud metadata addresses cannot be monitored.")
		case err != nil:
			ve.add("target_url", strings.TrimPrefix(err.Error(), "invalid monitor URL: "))
		default:
			m.TargetURL = u.String()
		}
	}
	if in.Method != nil {
		m.Method = strings.ToUpper(*in.Method)
	}
	if m.Method != "GET" && m.Method != "HEAD" {
		ve.add("method", "Method must be GET or HEAD.")
	}
	if in.ExpectedStatus != nil {
		m.ExpectedStatus = in.ExpectedStatus
	}
	if len(m.ExpectedStatus) == 0 || len(m.ExpectedStatus) > 10 {
		ve.add("expected_status", "Provide 1–10 expected status codes.")
	}
	for _, c := range m.ExpectedStatus {
		if c < 100 || c > 599 {
			ve.add("expected_status", "Status codes must be between 100 and 599.")
		}
	}
	if in.IntervalSeconds != nil {
		m.IntervalSeconds = *in.IntervalSeconds
	}
	if m.IntervalSeconds < s.MinInterval || m.IntervalSeconds > 86400 {
		ve.add("interval_seconds", fmt.Sprintf("Interval must be between %d and 86400 seconds.", s.MinInterval))
	}
	if in.TimeoutMs != nil {
		m.TimeoutMs = *in.TimeoutMs
	}
	if m.TimeoutMs < 500 || m.TimeoutMs > 30000 {
		ve.add("timeout_ms", "Timeout must be between 500 and 30000 ms.")
	} else if m.TimeoutMs >= m.IntervalSeconds*1000 {
		ve.add("timeout_ms", "Timeout must be shorter than the check interval.")
	}
	if in.DegradedThresholdMs != nil {
		m.DegradedThresholdMs = *in.DegradedThresholdMs
	}
	if m.DegradedThresholdMs < 50 || m.DegradedThresholdMs >= m.TimeoutMs {
		ve.add("degraded_threshold_ms", "Slow-response threshold must be at least 50 ms and below the timeout.")
	}
	if in.FailureThreshold != nil {
		m.FailureThreshold = *in.FailureThreshold
	}
	if m.FailureThreshold < 1 || m.FailureThreshold > 10 {
		ve.add("failure_threshold", "Failure threshold must be 1–10 consecutive checks.")
	}
	if in.RecoveryThreshold != nil {
		m.RecoveryThreshold = *in.RecoveryThreshold
	}
	if m.RecoveryThreshold < 1 || m.RecoveryThreshold > 10 {
		ve.add("recovery_threshold", "Recovery threshold must be 1–10 consecutive checks.")
	}
	if in.Regions != nil {
		m.Regions = slices.Compact(slices.Sorted(slices.Values(in.Regions)))
	}
	if len(m.Regions) == 0 || len(m.Regions) > len(s.Regions) {
		ve.add("regions", "Select at least one region.")
	}
	for _, r := range m.Regions {
		if !slices.Contains(s.Regions, r) {
			ve.add("regions", fmt.Sprintf("Unknown region %q.", r))
		}
	}
	if in.FollowRedirects != nil {
		m.FollowRedirects = *in.FollowRedirects
	}
	if in.Headers != nil {
		if len(in.Headers) > 10 {
			ve.add("headers", "At most 10 custom headers.")
		}
		clean := map[string]string{}
		for k, v := range in.Headers {
			ck := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(k))
			if !headerNameRe.MatchString(ck) || slices.Contains(forbiddenHeaders, ck) {
				ve.add("headers", fmt.Sprintf("Header %q is not allowed. Use the secret auth header for credentials.", k))
				continue
			}
			if len(v) > 512 || strings.ContainsAny(v, "\r\n") {
				ve.add("headers", fmt.Sprintf("Header %q value is invalid.", k))
				continue
			}
			clean[ck] = v
		}
		m.Config.Headers = clean
	}
	if in.OwnerUserID != nil {
		if *in.OwnerUserID == "" {
			m.OwnerUserID = nil
		} else if _, err := s.Store.MemberRole(ctx, q, actor.WorkspaceID, *in.OwnerUserID); err != nil {
			ve.add("owner_user_id", "Owner must be a member of this workspace.")
		} else {
			o := *in.OwnerUserID
			m.OwnerUserID = &o
		}
	}
	if in.AuthHeaderName != nil || in.AuthHeaderValue != nil {
		name := ""
		if in.AuthHeaderName != nil {
			name = textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(*in.AuthHeaderName))
		}
		if !headerNameRe.MatchString(name) || slices.Contains([]string{"Host", "Cookie", "Content-Length", "Transfer-Encoding", "Connection"}, name) {
			ve.add("auth_header_name", "Provide a valid header name, e.g. Authorization.")
		}
		if in.AuthHeaderValue == nil || len(*in.AuthHeaderValue) == 0 || len(*in.AuthHeaderValue) > 2048 || strings.ContainsAny(*in.AuthHeaderValue, "\r\n") {
			ve.add("auth_header_value", "Provide the secret value (1–2048 characters, single line).")
		}
	}
	return ve.orNil()
}

func (s *MonitorService) Create(ctx context.Context, actor Actor, in MonitorInput) (string, error) {
	if err := actor.require(model.RoleEngineer); err != nil {
		return "", err
	}
	m := s.defaults()
	m.WorkspaceID = actor.WorkspaceID
	if in.Enabled != nil {
		m.Enabled = *in.Enabled
	}
	var id string
	ev := &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "monitor.created", Severity: "info", SubjectType: "monitor"}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		n, err := s.Store.CountMonitors(ctx, tx, actor.WorkspaceID)
		if err != nil {
			return err
		}
		if n >= s.MaxMonitors {
			return conflict("This workspace already has the maximum of %d monitors.", s.MaxMonitors)
		}
		if err := s.apply(ctx, tx, actor, &m, in, true); err != nil {
			return err
		}
		id, err = s.Store.InsertMonitor(ctx, tx, m, actor.UserID)
		if err != nil {
			return err
		}
		if err := s.writeSecret(ctx, tx, actor.WorkspaceID, id, in); err != nil {
			return err
		}
		ev.SubjectID = id
		ev.Summary = fmt.Sprintf("%s created monitor %s", actor.Name, m.Name)
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("monitor.create", "monitor", id, map[string]any{"name": m.Name, "target_url": m.TargetURL}))
	})
	if err != nil {
		return "", err
	}
	publish(ctx, s.Pub, ev)
	return id, nil
}

func (s *MonitorService) writeSecret(ctx context.Context, tx pgx.Tx, wsID, monitorID string, in MonitorInput) error {
	if in.ClearAuthHeader {
		return s.Store.DeleteMonitorSecret(ctx, tx, monitorID)
	}
	if in.AuthHeaderName == nil || in.AuthHeaderValue == nil {
		return nil
	}
	enc, err := s.Box.Seal([]byte(*in.AuthHeaderValue), []byte(monitorID))
	if err != nil {
		return err
	}
	return s.Store.UpsertMonitorSecret(ctx, tx, wsID, monitorID, textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(*in.AuthHeaderName)), enc)
}

func (s *MonitorService) Update(ctx context.Context, actor Actor, id string, in MonitorInput) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		m, err := s.Store.MonitorForUpdate(ctx, tx, actor.WorkspaceID, id)
		if err != nil {
			return err
		}
		before := m
		if err := s.apply(ctx, tx, actor, &m, in, false); err != nil {
			return err
		}
		if err := s.Store.UpdateMonitor(ctx, tx, m); err != nil {
			return err
		}
		if err := s.writeSecret(ctx, tx, actor.WorkspaceID, id, in); err != nil {
			return err
		}
		if in.Enabled != nil && *in.Enabled != before.Enabled {
			if _, err := s.Store.SetEnabled(ctx, tx, actor.WorkspaceID, []string{id}, *in.Enabled); err != nil {
				return err
			}
		}
		changed := diffFields(before, m, in)
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "monitor.updated", Severity: "info", SubjectType: "monitor", SubjectID: id,
			Summary: fmt.Sprintf("%s edited %s (%s)", actor.Name, m.Name, strings.Join(changed, ", "))}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("monitor.update", "monitor", id, map[string]any{"changed": changed}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

func diffFields(a, b model.Monitor, in MonitorInput) []string {
	var out []string
	if a.Name != b.Name {
		out = append(out, "name")
	}
	if a.TargetURL != b.TargetURL {
		out = append(out, "target")
	}
	if a.IntervalSeconds != b.IntervalSeconds {
		out = append(out, "interval")
	}
	if a.TimeoutMs != b.TimeoutMs {
		out = append(out, "timeout")
	}
	if a.FailureThreshold != b.FailureThreshold || a.RecoveryThreshold != b.RecoveryThreshold {
		out = append(out, "thresholds")
	}
	if !slices.Equal(a.Regions, b.Regions) {
		out = append(out, "regions")
	}
	if !slices.Equal(a.ExpectedStatus, b.ExpectedStatus) {
		out = append(out, "expected status")
	}
	if in.Enabled != nil && *in.Enabled != a.Enabled {
		out = append(out, map[bool]string{true: "resumed", false: "paused"}[*in.Enabled])
	}
	if in.AuthHeaderValue != nil || in.ClearAuthHeader {
		out = append(out, "secret header")
	}
	if len(out) == 0 {
		out = append(out, "settings")
	}
	return out
}

// SetEnabled pauses or resumes several monitors at once.
func (s *MonitorService) SetEnabled(ctx context.Context, actor Actor, ids []string, enabled bool) (int, error) {
	if err := actor.require(model.RoleEngineer); err != nil {
		return 0, err
	}
	if len(ids) == 0 || len(ids) > 100 {
		return 0, &ValidationError{Fields: map[string]string{"ids": "Select 1–100 monitors."}}
	}
	var changed []string
	ev := &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "monitor.updated", Severity: "info"}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		changed, err = s.Store.SetEnabled(ctx, tx, actor.WorkspaceID, ids, enabled)
		if err != nil || len(changed) == 0 {
			return err
		}
		verb := map[bool]string{true: "resumed", false: "paused"}[enabled]
		ev.Summary = fmt.Sprintf("%s %s %d monitor(s)", actor.Name, verb, len(changed))
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("monitor."+verb, "monitor", "", map[string]any{"ids": changed}))
	})
	if err == nil && len(changed) > 0 {
		publish(ctx, s.Pub, ev)
	}
	return len(changed), err
}

// Delete soft-deletes a monitor (owner only). An open incident is resolved
// manually with an explanatory timeline entry so it cannot stay open forever.
func (s *MonitorService) Delete(ctx context.Context, actor Actor, id string) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		m, err := s.Store.MonitorForUpdate(ctx, tx, actor.WorkspaceID, id)
		if err != nil {
			return err
		}
		if err := s.Store.SoftDeleteMonitor(ctx, tx, actor.WorkspaceID, id); err != nil {
			return err
		}
		var incID *string
		_ = tx.QueryRow(ctx, `UPDATE incidents SET status = 'resolved', resolved_at = now(), resolution = 'manual', resolved_by = $2,
			updated_at = now() WHERE monitor_id = $1 AND status <> 'resolved' RETURNING id`, id, actor.UserID).Scan(&incID)
		if incID != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, actor_user_id, type, body)
				VALUES ($1, $2, 'user', $3, 'resolved', 'Resolved because the monitor was deleted.')`, *incID, actor.WorkspaceID, actor.UserID); err != nil {
				return err
			}
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "monitor.deleted", Severity: "warning", SubjectType: "monitor", SubjectID: id,
			Summary: fmt.Sprintf("%s deleted monitor %s", actor.Name, m.Name)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("monitor.delete", "monitor", id, map[string]any{"name": m.Name}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

// RunNow creates (or returns the already-active) manual run and dispatches it.
func (s *MonitorService) RunNow(ctx context.Context, actor Actor, id string) (model.Run, error) {
	if err := actor.require(model.RoleEngineer); err != nil {
		return model.Run{}, err
	}
	m, err := s.Store.Monitor(ctx, actor.WorkspaceID, id)
	if err != nil {
		return model.Run{}, err
	}
	run, created, err := s.Store.CreateManualRun(ctx, actor.WorkspaceID, m.ID, m.Regions[0])
	if err != nil {
		return model.Run{}, err
	}
	if created {
		if err := s.Queue.Enqueue(ctx, run.Region, run.ID); err == nil {
			_ = s.Store.MarkEnqueued(ctx, run.ID)
		}
		_ = s.Store.Audit(ctx, nil, actor.audit("monitor.run_now", "monitor", m.ID, map[string]any{"run_id": run.ID}))
	}
	return run, nil
}
