// Package notify implements alert routing as a transactional outbox:
// Enqueue runs inside the same transaction as the incident change that caused
// it, and Notifier delivers pending rows with retries afterwards.
package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/domain"
)

const (
	EventOpened       = "incident.opened"
	EventAcknowledged = "incident.acknowledged"
	EventResolved     = "incident.resolved"
)

func ValidEvent(e string) bool {
	return e == EventOpened || e == EventAcknowledged || e == EventResolved
}

// IncidentRef is the information needed to route and render a notification.
type IncidentRef struct {
	ID            string
	WorkspaceID   string
	WorkspaceSlug string
	Number        int
	Title         string
	Severity      string
	MonitorID     string
	MonitorName   string
	ServiceID     string
	ServiceName   string
	TargetURL     string
	OpenedAt      time.Time
	ResolvedAt    *time.Time
	Resolution    string
	ErrorSummary  string
	ActorName     string
}

type matchedRule struct {
	id, name, channelID, minSeverity string
	cooldown                         int
}

// Enqueue writes one notification_attempts row per matching alert rule.
// Deduplication: dedupe_key = rule:incident:event is UNIQUE, so replays of the
// same transition can never notify twice. Cooldown: an "opened" notification
// for the same rule and monitor within cooldown_seconds is recorded as
// suppressed (visible in the outbox) instead of sent; follow-up events for a
// suppressed incident are suppressed too.
func Enqueue(ctx context.Context, tx pgx.Tx, inc IncidentRef, event, appURL string) (created, suppressed int, err error) {
	rows, err := tx.Query(ctx, `
		SELECT r.id, r.name, r.channel_id, r.min_severity, r.cooldown_seconds
		FROM alert_rules r
		JOIN notification_channels c ON c.id = r.channel_id AND c.enabled
		WHERE r.workspace_id = $1 AND r.enabled AND $2 = ANY(r.events)
		  AND (r.service_id IS NULL OR r.service_id = NULLIF($3, '')::uuid)
		ORDER BY r.created_at`, inc.WorkspaceID, event, inc.ServiceID)
	if err != nil {
		return 0, 0, err
	}
	var rules []matchedRule
	for rows.Next() {
		var m matchedRule
		if err := rows.Scan(&m.id, &m.name, &m.channelID, &m.minSeverity, &m.cooldown); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if domain.SeverityAtLeast(domain.Severity(inc.Severity), domain.Severity(m.minSeverity)) {
			rules = append(rules, m)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	msg := Render(inc, event, appURL)
	payload, _ := json.Marshal(msg.Payload)

	for _, r := range rules {
		status, reason := "pending", ""
		switch event {
		case EventOpened:
			if r.cooldown > 0 && inc.MonitorID != "" {
				var recent bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (
					SELECT 1 FROM notification_attempts
					WHERE rule_id = $1 AND monitor_id = $2 AND event_type = $3
					  AND status IN ('pending', 'sent') AND created_at > now() - make_interval(secs => $4))`,
					r.id, inc.MonitorID, EventOpened, r.cooldown).Scan(&recent); err != nil {
					return created, suppressed, err
				}
				if recent {
					status, reason = "suppressed", fmt.Sprintf("cooldown: monitor already alerted on this rule within %ds", r.cooldown)
				}
			}
		default:
			var openedStatus *string
			err := tx.QueryRow(ctx, `SELECT status FROM notification_attempts WHERE dedupe_key = $1`,
				dedupeKey(r.id, inc.ID, EventOpened)).Scan(&openedStatus)
			if err == nil && openedStatus != nil && *openedStatus == "suppressed" {
				status, reason = "suppressed", "opening notification for this incident was suppressed by cooldown"
			} else if err != nil && err != pgx.ErrNoRows {
				return created, suppressed, err
			}
		}

		var monitorID any
		if inc.MonitorID != "" {
			monitorID = inc.MonitorID
		}
		var suppressedReason any
		if reason != "" {
			suppressedReason = reason
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO notification_attempts
				(workspace_id, rule_id, channel_id, incident_id, monitor_id, event_type, dedupe_key, status, suppressed_reason, subject, body, payload)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (dedupe_key) DO NOTHING`,
			inc.WorkspaceID, r.id, r.channelID, inc.ID, monitorID, event, dedupeKey(r.id, inc.ID, event),
			status, suppressedReason, msg.Subject, msg.Body, payload)
		if err != nil {
			return created, suppressed, err
		}
		if tag.RowsAffected() == 0 {
			continue // duplicate transition: already notified
		}
		created++
		if status == "suppressed" {
			suppressed++
			if _, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, type, body, data)
				VALUES ($1, $2, 'system', 'notification_suppressed', $3, $4)`,
				inc.ID, inc.WorkspaceID, fmt.Sprintf("Notification via rule %q suppressed: %s", r.name, reason),
				mustJSON(map[string]any{"rule_id": r.id, "event": event})); err != nil {
				return created, suppressed, err
			}
		}
	}
	return created, suppressed, nil
}

func dedupeKey(ruleID, incidentID, event string) string {
	return ruleID + ":" + incidentID + ":" + event
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

type Message struct {
	Subject string
	Body    string
	Payload map[string]any
}

// Render produces the subject, plain-text body and webhook payload. Internal
// channels may include the monitor target; public status pages never use this.
func Render(inc IncidentRef, event, appURL string) Message {
	ref := fmt.Sprintf("INC-%d", inc.Number)
	sev := strings.ToUpper(inc.Severity)
	link := fmt.Sprintf("%s/w/%s/incidents/%s", strings.TrimRight(appURL, "/"), inc.WorkspaceSlug, inc.ID)
	var subject string
	var lines []string
	switch event {
	case EventOpened:
		subject = fmt.Sprintf("[%s] %s opened: %s", sev, ref, inc.Title)
		lines = append(lines, fmt.Sprintf("%s opened at %s UTC.", ref, inc.OpenedAt.UTC().Format("2006-01-02 15:04:05")))
		if inc.ErrorSummary != "" {
			lines = append(lines, "Evidence: "+inc.ErrorSummary)
		}
	case EventAcknowledged:
		subject = fmt.Sprintf("[%s] %s acknowledged: %s", sev, ref, inc.Title)
		who := inc.ActorName
		if who == "" {
			who = "an engineer"
		}
		lines = append(lines, fmt.Sprintf("%s was acknowledged by %s.", ref, who))
	case EventResolved:
		how := "automatic recovery"
		if inc.Resolution == "manual" {
			how = "resolved manually"
		}
		subject = fmt.Sprintf("[%s] %s resolved (%s): %s", sev, ref, how, inc.Title)
		if inc.ResolvedAt != nil {
			lines = append(lines, fmt.Sprintf("Resolved at %s UTC after %s.", inc.ResolvedAt.UTC().Format("2006-01-02 15:04:05"),
				HumanDuration(inc.ResolvedAt.Sub(inc.OpenedAt))))
		}
	}
	if inc.ServiceName != "" {
		lines = append(lines, "Service: "+inc.ServiceName)
	}
	if inc.MonitorName != "" {
		lines = append(lines, "Monitor: "+inc.MonitorName)
	}
	if inc.TargetURL != "" {
		lines = append(lines, "Target: "+inc.TargetURL)
	}
	lines = append(lines, "", "Open in Sentinel: "+link)
	payload := map[string]any{
		"event": event,
		"incident": map[string]any{
			"id": inc.ID, "number": inc.Number, "reference": ref, "title": inc.Title, "severity": inc.Severity,
			"opened_at": inc.OpenedAt.UTC(), "resolved_at": inc.ResolvedAt, "resolution": inc.Resolution, "url": link,
		},
		"monitor": map[string]any{"id": inc.MonitorID, "name": inc.MonitorName},
		"service": map[string]any{"id": inc.ServiceID, "name": inc.ServiceName},
	}
	return Message{Subject: subject, Body: strings.Join(lines, "\n"), Payload: payload}
}

// HumanDuration renders e.g. "4m 12s" or "1h 03m".
func HumanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %02ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}
