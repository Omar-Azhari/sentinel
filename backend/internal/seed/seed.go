// Package seed creates the demo workspace: a fictional Australian retailer
// ("Corella Commerce") with five services, monitors pointed at the local
// controlled target, 30 days of synthetic check history and three past
// incidents. Every seeded check row has synthetic=true and trigger='seed';
// seeded incidents have synthetic=true. The UI labels both. Nothing here is
// real customer data or a real measurement.
package seed

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/auth"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/secretbox"
)

type Options struct {
	TargetBaseURL   string // e.g. http://127.0.0.1:8090
	Password        string // demo password for all seeded users
	IntervalSeconds int    // live check interval for seeded monitors
	HistoryDays     int
	Now             time.Time
}

type user struct{ key, email, name string }

var users = []user{
	{"mei", "mei@corella.example", "Mei Tanaka"},
	{"liam", "liam@corella.example", "Liam O'Connor"},
	{"priya", "priya@corella.example", "Priya Raman"},
	{"noah", "noah@bilby.example", "Noah Fitzgerald"},
}

type svc struct {
	key, name, desc string
	tier            int
	slo             float64
	latencyMs       int
	public          string
	publicDesc      string
}

var services = []svc{
	{"checkout-api", "Checkout API", "Cart, pricing and payment orchestration for corella.example.", 1, 99.9, 400, "Checkout", "Adding to cart and paying for orders."},
	{"identity", "Identity", "Sign-in, sessions and token issuance.", 1, 99.9, 300, "Sign-in", "Signing in to your Corella account."},
	{"asset-cdn", "Asset CDN", "Product images and static assets.", 2, 99.5, 250, "Images and static assets", "Product photos and site assets."},
	{"notification-worker", "Notification Worker", "Order emails and SMS dispatch.", 3, 99.0, 800, "Email and SMS notifications", "Order confirmations and delivery updates."},
	{"customer-portal", "Customer Portal", "Account, orders and returns web app.", 2, 99.5, 600, "Customer portal", "Your account, orders and returns."},
}

type mon struct {
	key, name, service, path string
	regions                  []string
	degradedMs               int
	baseMs, jitterMs         int
	pausedDaysAgo            int // >0: paused this many days ago
}

var monitors = []mon{
	{"checkout-health", "Checkout API health", "checkout-api", "/checkout-api/health", []string{"syd", "sin"}, 800, 55, 40, 0},
	{"checkout-cart", "Checkout cart service", "checkout-api", "/checkout-api/cart", []string{"syd"}, 800, 70, 50, 0},
	{"identity-health", "Identity health", "identity", "/identity/health", []string{"syd", "sin"}, 600, 35, 25, 0},
	{"identity-oidc", "OIDC discovery document", "identity", "/identity/.well-known/openid-configuration", []string{"syd"}, 600, 30, 20, 0},
	{"cdn-health", "Asset CDN edge", "asset-cdn", "/asset-cdn/health", []string{"syd"}, 400, 12, 10, 0},
	{"cdn-bundle", "Storefront JS bundle", "asset-cdn", "/asset-cdn/static/app.js", []string{"sin"}, 400, 15, 12, 0},
	{"notify-health", "Notification worker heartbeat", "notification-worker", "/notification-worker/health", []string{"syd"}, 1500, 70, 60, 0},
	{"portal-health", "Customer portal", "customer-portal", "/customer-portal/health", []string{"syd"}, 1200, 110, 80, 0},
	{"portal-login", "Customer portal login page", "customer-portal", "/customer-portal/login", []string{"syd"}, 1200, 120, 90, 3},
}

// pastIncident describes a synthetic outage written into the history.
type pastIncident struct {
	number                int
	monitor               string
	daysAgo               int
	startHourUTC, minute  int
	durationMin           int
	mode                  string // http503 | timeout | slow
	severity, title       string
	ackBy, resolvedBy     string // user keys; resolvedBy "" = auto
	ackAfterMin           int
	note                  string
	publicTitle, publicIm string
	publicUpdates         [][2]string // status, body
}

var past = []pastIncident{
	{1001, "checkout-health", 9, 1, 10, 37, "http503", "sev1", "Checkout API health returning HTTP 503", "liam", "", 4,
		"Payment provider connection pool exhausted after a config push. Rolled back pool size; errors clearing.",
		"Checkout errors for some customers", "major",
		[][2]string{{"investigating", "Some customers are seeing errors when paying for orders. We are investigating."},
			{"identified", "We have identified a configuration change that caused payment errors and are rolling it back."},
			{"resolved", "Checkout is working normally again. Orders placed during the incident were not charged."}}},
	{1002, "cdn-health", 17, 22, 40, 12, "timeout", "sev2", "Asset CDN edge timed out after 5000 ms", "mei", "mei", 6,
		"Edge cache node in the primary POP stopped responding; traffic failed over. Resolved manually after confirming failover.",
		"", "", nil},
	{1003, "notify-health", 2, 6, 5, 25, "http503", "sev3", "Notification worker heartbeat returning HTTP 500", "liam", "", 11,
		"SMS provider rate-limited us during a promotion send. Backlog drained after the limit reset.", "", "", nil},
}

// Reset drops the schema, re-applies migrations and seeds. Callers must
// refuse to run this in production.
func Reset(ctx context.Context, pool *pgxpool.Pool, box *secretbox.Box, opts Options) error {
	if err := db.ResetSchema(ctx, pool); err != nil {
		return err
	}
	if _, err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	return Seed(ctx, pool, box, opts)
}

// ErrAlreadySeeded is returned by Seed when the demo workspace exists.
var ErrAlreadySeeded = errors.New("demo workspace already exists; use reset to recreate it")

func Seed(ctx context.Context, pool *pgxpool.Pool, box *secretbox.Box, opts Options) error {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.IntervalSeconds == 0 {
		opts.IntervalSeconds = 30
	}
	if opts.HistoryDays == 0 {
		opts.HistoryDays = 30
	}
	opts.TargetBaseURL = strings.TrimRight(opts.TargetBaseURL, "/")
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE slug = 'corella')`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrAlreadySeeded
	}
	hash, err := auth.HashPassword(opts.Password)
	if err != nil {
		return err
	}
	return db.InTx(ctx, pool, func(tx pgx.Tx) error {
		s := &seeder{tx: tx, box: box, opts: opts, users: map[string]string{}, services: map[string]string{}, monitors: map[string]string{}, intervals: map[string]int{}}
		return s.run(ctx, hash)
	})
}

type seeder struct {
	tx        pgx.Tx
	box       *secretbox.Box
	opts      Options
	ws, bilby string
	users     map[string]string
	services  map[string]string
	monitors  map[string]string
	intervals map[string]int

	pendingPublic []publicRef
}

func (s *seeder) run(ctx context.Context, hash string) error {
	tx := s.tx
	now := s.opts.Now
	created := now.AddDate(0, 0, -s.opts.HistoryDays-1)
	if err := tx.QueryRow(ctx, `INSERT INTO workspaces (slug, name, display_timezone, created_at) VALUES ('corella', 'Corella Commerce', 'Australia/Sydney', $1) RETURNING id`, created).Scan(&s.ws); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO workspaces (slug, name, display_timezone, created_at) VALUES ('bilby', 'Bilby Analytics', 'Australia/Perth', $1) RETURNING id`, created).Scan(&s.bilby); err != nil {
		return err
	}
	for _, u := range users {
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO users (email, name, password_hash, created_at) VALUES ($1, $2, $3, $4) RETURNING id`, u.email, u.name, hash, created).Scan(&id); err != nil {
			return err
		}
		s.users[u.key] = id
	}
	for _, m := range [][3]string{{s.ws, "mei", "owner"}, {s.ws, "liam", "engineer"}, {s.ws, "priya", "viewer"}, {s.bilby, "noah", "owner"}} {
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (workspace_id, user_id, role, created_at) VALUES ($1, $2, $3, $4)`, m[0], s.users[m[1]], m[2], created); err != nil {
			return err
		}
	}
	for i, sv := range services {
		var id string
		owner := s.users["liam"]
		if sv.tier == 1 {
			owner = s.users["mei"]
		}
		if err := tx.QueryRow(ctx, `INSERT INTO services (workspace_id, name, slug, description, tier, owner_user_id, slo_availability_target,
			slo_latency_threshold_ms, slo_latency_target, position, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 95, $9, $10) RETURNING id`,
			s.ws, sv.name, sv.key, sv.desc, sv.tier, owner, sv.slo, sv.latencyMs, i, created).Scan(&id); err != nil {
			return err
		}
		s.services[sv.key] = id
	}
	for _, m := range monitors {
		interval := s.opts.IntervalSeconds
		if m.key == "portal-login" || m.key == "identity-oidc" {
			interval = max(interval, 60)
		}
		s.intervals[m.key] = interval
		var paused *time.Time
		enabled := true
		if m.pausedDaysAgo > 0 {
			t := now.AddDate(0, 0, -m.pausedDaysAgo)
			paused, enabled = &t, false
		}
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO monitors (workspace_id, service_id, name, target_url, interval_seconds, timeout_ms,
			degraded_threshold_ms, failure_threshold, recovery_threshold, regions, enabled, paused_at, owner_user_id, next_run_at, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 3, 2, $8, $9, $10, $11, now(), $12, $13, $13) RETURNING id`,
			s.ws, s.services[m.service], m.name, s.opts.TargetBaseURL+m.path, interval, min(5000, interval*1000-1000), m.degradedMs,
			m.regions, enabled, paused, s.users["liam"], s.users["mei"], created).Scan(&id); err != nil {
			return err
		}
		s.monitors[m.key] = id
		if _, err := tx.Exec(ctx, `INSERT INTO monitor_state (monitor_id, workspace_id) VALUES ($1, $2)`, id, s.ws); err != nil {
			return err
		}
		for _, r := range m.regions {
			if _, err := tx.Exec(ctx, `INSERT INTO monitor_region_state (monitor_id, region) VALUES ($1, $2)`, id, r); err != nil {
				return err
			}
		}
		if err := s.history(ctx, m, id, created, now, paused); err != nil {
			return fmt.Errorf("history for %s: %w", m.key, err)
		}
	}
	for _, p := range past {
		if err := s.applyIncident(ctx, p); err != nil {
			return fmt.Errorf("incident %d: %w", p.number, err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE workspaces SET incident_seq = (SELECT max(number) FROM incidents WHERE workspace_id = $1) WHERE id = $1`, s.ws); err != nil {
		return err
	}
	if err := s.alerting(ctx); err != nil {
		return err
	}
	if err := s.statusPage(ctx); err != nil {
		return err
	}
	if err := s.bilbyTenant(ctx); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO workspace_events (workspace_id, kind, severity, summary, data) VALUES ($1, 'demo.seeded', 'info', $2, '{}')`,
		s.ws, fmt.Sprintf("Demo workspace created with %d days of synthetic check history (labelled synthetic).", s.opts.HistoryDays))
	return err
}

// history writes one check every 5 minutes per region from created until 10
// minutes ago, using a deterministic hash so a reset gives identical data.
// Latency follows a daily curve in Sydney time with a small heavy tail.
func (s *seeder) history(ctx context.Context, m mon, monitorID string, from, now time.Time, paused *time.Time) error {
	to := now.Add(-10 * time.Minute)
	if paused != nil {
		to = *paused
	}
	for _, region := range m.regions {
		_, err := s.tx.Exec(ctx, `WITH gen AS MATERIALIZED (
				SELECT gen_random_uuid() AS id, ts,
					greatest(1, round(
						($4 + $5 * ((abs(hashtext($1::text || $3 || ts::text)) % 1000) / 1000.0))
						* (1 + 0.35 * greatest(0, sin(pi() * (extract(hour FROM ts AT TIME ZONE 'Australia/Sydney') - 7) / 14)))
						* CASE WHEN (abs(hashtext($3 || ts::text || $1::text)) % 1000) > 988 THEN 3.2 ELSE 1 END
					))::int AS latency
				FROM generate_series(date_bin('5 minutes', $6::timestamptz, 'epoch'), $7::timestamptz, interval '5 minutes') ts
			), runs AS (
				INSERT INTO scheduled_runs (id, workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, claimed_by,
					enqueued_at, started_at, finished_at, created_at)
				SELECT id, $2::uuid, $1::uuid, $3, 'seed', ts, 'completed', 1, 'seed', ts, ts, ts + make_interval(secs => latency / 1000.0), ts FROM gen
			)
			INSERT INTO check_results (run_id, workspace_id, monitor_id, region, trigger, scheduled_at, checked_at, latency_ms, outcome,
				status_code, timing, response_bytes, applied, synthetic, worker_id)
			SELECT id, $2::uuid, $1::uuid, $3, 'seed', ts, ts, latency, CASE WHEN latency > $8 THEN 'degraded' ELSE 'up' END, 200,
				jsonb_build_object('dns_ms', 1, 'connect_ms', 1, 'tls_ms', 0, 'wait_ms', greatest(latency - 3, 0), 'transfer_ms', 1,
					'total_ms', latency, 'redirects', 0), 64, true, true, 'seed'
			FROM gen`,
			monitorID, s.ws, region, m.baseMs, m.jitterMs, from, to, m.degradedMs)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *seeder) applyIncident(ctx context.Context, p pastIncident) error {
	tx := s.tx
	day := s.opts.Now.AddDate(0, 0, -p.daysAgo).Truncate(24 * time.Hour)
	start := day.Add(time.Duration(p.startHourUTC)*time.Hour + time.Duration(p.minute)*time.Minute)
	end := start.Add(time.Duration(p.durationMin) * time.Minute)
	mid := s.monitors[p.monitor]
	var m mon
	for _, x := range monitors {
		if x.key == p.monitor {
			m = x
		}
	}
	switch p.mode {
	case "http503":
		code := 503
		if strings.Contains(p.title, "500") {
			code = 500
		}
		_, err := tx.Exec(ctx, `UPDATE check_results SET outcome = 'down', status_code = $4, error_category = 'http_status',
			error_detail = $5, latency_ms = 8 + (abs(hashtext(run_id::text)) % 20) WHERE monitor_id = $1 AND checked_at >= $2 AND checked_at < $3`,
			mid, start, end, code, fmt.Sprintf("expected status 200, got %d", code))
		if err != nil {
			return err
		}
	case "timeout":
		_, err := tx.Exec(ctx, `UPDATE check_results SET outcome = 'down', status_code = NULL, error_category = 'timeout',
			error_detail = 'no complete response within 5000 ms', latency_ms = NULL, timing = NULL WHERE monitor_id = $1 AND checked_at >= $2 AND checked_at < $3`,
			mid, start, end)
		if err != nil {
			return err
		}
	}
	// Latency creeping up before the 1001 failure gives the summary real evidence to find.
	if p.number == 1001 {
		if _, err := tx.Exec(ctx, `UPDATE check_results SET latency_ms = latency_ms * 4 + 300,
			outcome = CASE WHEN latency_ms * 4 + 300 > $4 THEN 'degraded' ELSE outcome END
			WHERE monitor_id = $1 AND checked_at >= $2 AND checked_at < $3`, mid, start.Add(-15*time.Minute), start, m.degradedMs); err != nil {
			return err
		}
	}
	var firstFail, lastFail time.Time
	var fails int
	var triggerRun string
	if err := tx.QueryRow(ctx, `SELECT min(checked_at), max(checked_at), count(*), (array_agg(run_id::text ORDER BY checked_at))[least(3, count(*))]
		FROM check_results WHERE monitor_id = $1 AND outcome = 'down' AND checked_at >= $2 AND checked_at < $3`, mid, start, end).
		Scan(&firstFail, &lastFail, &fails, &triggerRun); err != nil {
		return err
	}
	// Seeded history is every 5 minutes, so the third failure opens the incident.
	opened := firstFail.Add(10 * time.Minute)
	ackAt := opened.Add(time.Duration(p.ackAfterMin) * time.Minute)
	resolvedAt := end.Add(5 * time.Minute)
	resolution := "auto"
	var resolvedBy *string
	if p.resolvedBy != "" {
		resolution = "manual"
		v := s.users[p.resolvedBy]
		resolvedBy = &v
		resolvedAt = end.Add(2 * time.Minute)
	}
	var incID string
	if err := tx.QueryRow(ctx, `INSERT INTO incidents (workspace_id, number, monitor_id, service_id, title, severity, status, recovery_state,
		opened_at, first_failure_at, last_failure_at, failure_count, trigger_run_id, acknowledged_at, acknowledged_by, assignee_user_id,
		resolved_at, resolved_by, resolution, synthetic, created_at, updated_at)
		VALUES ($1, $2, $3, (SELECT service_id FROM monitors WHERE id = $3), $4, $5, 'resolved', 'recovered', $6, $7, $8, $9, $10, $11, $12, $12,
			$13, $14, $15, true, $6, $13) RETURNING id`,
		s.ws, p.number, mid, p.title, p.severity, opened, firstFail, lastFail, fails, triggerRun, ackAt, s.users[p.ackBy],
		resolvedAt, resolvedBy, resolution).Scan(&incID); err != nil {
		return err
	}
	type ev struct {
		at               time.Time
		actor, typ, body string
		user             string
		run              *string
		data             string
	}
	evs := []ev{
		{opened, "system", "opened", fmt.Sprintf("Opened after 3 consecutive failed checks. First failure at %s UTC.", firstFail.Format("15:04")), "", &triggerRun,
			fmt.Sprintf(`{"severity":%q,"failure_threshold":3}`, p.severity)},
		{opened.Add(30 * time.Second), "system", "notification_sent", "Sent to Platform on-call (email) via local outbox.", "", nil, `{"via":"local_outbox"}`},
		{ackAt, "user", "acknowledged", "", p.ackBy, nil, "{}"},
		{ackAt.Add(3 * time.Minute), "user", "note", p.note, p.ackBy, nil, "{}"},
	}
	if resolution == "auto" {
		evs = append(evs, ev{end, "system", "recovery_detected", "Checks passing again; waiting for 2 consecutive successes.", "", nil, "{}"},
			ev{resolvedAt, "system", "resolved", "Resolved automatically after 2 consecutive successful checks.", "", nil, `{"resolution":"auto"}`})
	} else {
		evs = append(evs, ev{resolvedAt, "user", "resolved", "Resolved manually.", p.resolvedBy, nil, `{"resolution":"manual"}`})
	}
	for _, e := range evs {
		var uid *string
		if e.user != "" {
			v := s.users[e.user]
			uid = &v
		}
		if _, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, at, actor_type, actor_user_id, type, body, data, check_run_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)`, incID, s.ws, e.at, e.actor, uid, e.typ, e.body, e.data, e.run); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_events (workspace_id, at, kind, severity, subject_type, subject_id, summary) VALUES
		($1, $2, 'incident.opened', 'critical', 'incident', $3, $4), ($1, $5, 'incident.resolved', 'positive', 'incident', $3, $6)`,
		s.ws, opened, incID, fmt.Sprintf("INC-%d opened: %s", p.number, p.title), resolvedAt, fmt.Sprintf("INC-%d resolved (%s)", p.number, resolution)); err != nil {
		return err
	}
	s.pendingPublic = append(s.pendingPublic, publicRef{p: p, incidentID: incID, start: opened, end: resolvedAt})
	return nil
}

type publicRef struct {
	p          pastIncident
	incidentID string
	start, end time.Time
}

func (s *seeder) alerting(ctx context.Context) error {
	tx := s.tx
	type ch struct{ name, typ, addr, hint string }
	chans := []ch{
		{"Platform on-call (email)", "email", "oncall@corella.example", "o•••@corella.example"},
		{"#ops-alerts (Slack)", "slack", "https://hooks.example.com/services/corella-ops", "hooks.example.com/•••"},
	}
	ids := []string{}
	for _, c := range chans {
		var id string
		if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()`).Scan(&id); err != nil {
			return err
		}
		enc, err := s.box.Seal([]byte(c.addr), []byte(id))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO notification_channels (id, workspace_id, name, type, target_hint, secret_enc, delivery_mode)
			VALUES ($1, $2, $3, $4, $5, $6, 'local_outbox')`, id, s.ws, c.name, c.typ, c.hint, enc); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO alert_rules (workspace_id, name, channel_id, min_severity, events, cooldown_seconds) VALUES
		($1, 'Page on-call for SEV1 and SEV2', $2, 'sev2', '{incident.opened,incident.acknowledged,incident.resolved}', 900),
		($1, 'All incidents to #ops-alerts', $3, 'sev3', '{incident.opened,incident.resolved}', 600)`, s.ws, ids[0], ids[1]); err != nil {
		return err
	}
	// Historical outbox rows for the seeded incidents, matching the events above.
	_, err := tx.Exec(ctx, `INSERT INTO notification_attempts (workspace_id, rule_id, channel_id, incident_id, monitor_id, event_type, dedupe_key,
			status, attempts, delivered_via, subject, body, created_at, sent_at, next_attempt_at)
		SELECT i.workspace_id, r.id, r.channel_id, i.id, i.monitor_id, 'incident.opened', r.id || ':' || i.id || ':incident.opened', 'sent', 1, 'local_outbox',
			'[' || upper(i.severity) || '] INC-' || i.number || ' opened: ' || i.title, 'Synthetic historical notification for seeded incident.',
			i.opened_at + interval '20 seconds', i.opened_at + interval '25 seconds', i.opened_at
		FROM incidents i JOIN alert_rules r ON r.workspace_id = i.workspace_id
		WHERE i.workspace_id = $1 AND (r.min_severity = 'sev3' OR i.severity IN ('sev1', 'sev2'))`, s.ws)
	return err
}

func (s *seeder) statusPage(ctx context.Context) error {
	tx := s.tx
	var page string
	pubAt := s.opts.Now.AddDate(0, 0, -20)
	if err := tx.QueryRow(ctx, `INSERT INTO status_pages (workspace_id, slug, title, intro, published_title, published_intro, published_at, published_by, draft_updated_at)
		VALUES ($1, 'corella', 'Corella Commerce status', $2, 'Corella Commerce status', $2, $3, $4, $3) RETURNING id`,
		s.ws, "Live status of corella.example shopping, sign-in and delivery notifications. Times are shown in your browser's time zone.",
		pubAt, s.users["mei"]).Scan(&page); err != nil {
		return err
	}
	comp := map[string]string{}
	for i, sv := range services {
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO public_components (status_page_id, workspace_id, service_id, display_name, description, position,
			draft_included, published, published_display_name, published_description, published_position)
			VALUES ($1, $2, $3, $4, $5, $6, true, true, $4, $5, $6) RETURNING id`, page, s.ws, s.services[sv.key], sv.public, sv.publicDesc, i).Scan(&id); err != nil {
			return err
		}
		comp[sv.key] = id
	}
	for _, ref := range s.pendingPublic {
		if ref.p.publicTitle == "" {
			continue
		}
		svcKey := ""
		for _, m := range monitors {
			if m.key == ref.p.monitor {
				svcKey = m.service
			}
		}
		var si string
		if err := tx.QueryRow(ctx, `INSERT INTO status_incidents (status_page_id, workspace_id, incident_id, title, impact, component_ids, current_status,
			created_by, created_at, first_published_at, resolved_at) VALUES ($1, $2, $3, $4, $5, ARRAY[$6::uuid], 'resolved', $7, $8, $8, $9) RETURNING id`,
			page, s.ws, ref.incidentID, ref.p.publicTitle, ref.p.publicIm, comp[svcKey], s.users["liam"], ref.start.Add(3*time.Minute), ref.end).Scan(&si); err != nil {
			return err
		}
		n := len(ref.p.publicUpdates)
		for i, u := range ref.p.publicUpdates {
			at := ref.start.Add(3 * time.Minute).Add(time.Duration(i) * ref.end.Sub(ref.start) / time.Duration(n))
			if i == n-1 {
				at = ref.end
			}
			if _, err := tx.Exec(ctx, `INSERT INTO status_updates (status_incident_id, workspace_id, status, body, state, created_by, created_at, published_at, published_by)
				VALUES ($1, $2, $3, $4, 'published', $5, $6, $6, $5)`, si, s.ws, u[0], u[1], s.users["liam"], at); err != nil {
				return err
			}
		}
	}
	return nil
}

// bilbyTenant is a second workspace used to demonstrate and test isolation.
func (s *seeder) bilbyTenant(ctx context.Context) error {
	tx := s.tx
	var svcID, monID string
	if err := tx.QueryRow(ctx, `INSERT INTO services (workspace_id, name, slug, description, tier) VALUES ($1, 'Ingest API', 'ingest-api', 'Event ingestion endpoint.', 2) RETURNING id`, s.bilby).Scan(&svcID); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO monitors (workspace_id, service_id, name, target_url, interval_seconds, timeout_ms, regions, next_run_at, created_by)
		VALUES ($1, $2, 'Ingest API health', $3, 60, 5000, '{syd}', now(), $4) RETURNING id`, s.bilby, svcID, s.opts.TargetBaseURL+"/identity/health", s.users["noah"]).Scan(&monID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO monitor_state (monitor_id, workspace_id) VALUES ($1, $2)`, monID, s.bilby); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO monitor_region_state (monitor_id, region) VALUES ($1, 'syd')`, monID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO status_pages (workspace_id, slug, title) VALUES ($1, 'bilby', 'Bilby Analytics status')`, s.bilby)
	return err
}
