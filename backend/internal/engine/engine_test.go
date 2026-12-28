package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"sentinel/internal/checker"
	"sentinel/internal/domain"
	"sentinel/internal/engine"
	"sentinel/internal/events"
	"sentinel/internal/testutil"
)

type harness struct {
	t   *testing.T
	f   testutil.Fixture
	eng *engine.Engine
	at  time.Time
}

func setup(t *testing.T) *harness {
	pool := testutil.DB(t, "engine")
	testutil.Reset(t, pool)
	f := testutil.Workspace(t, pool, "acme")
	return &harness{t: t, f: f, eng: &engine.Engine{Pool: pool, Pub: events.NopPublisher{}, AppURL: "http://localhost"},
		at: time.Now().UTC().Truncate(time.Second).Add(-time.Hour)}
}

// claim inserts a running run with a claim token, as a worker would hold it.
func (h *harness) claim(monitorID, region string, scheduledAt time.Time) engine.RunRef {
	h.t.Helper()
	ref := engine.RunRef{WorkspaceID: h.f.WorkspaceID, MonitorID: monitorID, Region: region, Trigger: "schedule", ScheduledAt: scheduledAt, WorkerID: "test"}
	err := h.f.Pool.QueryRow(context.Background(), `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts,
		claim_token, claimed_by, lease_expires_at, started_at) VALUES ($1, $2, $3, 'schedule', $4, 'running', 1, gen_random_uuid(), 'test', now() + interval '1 minute', now())
		RETURNING id, claim_token`, h.f.WorkspaceID, monitorID, region, scheduledAt).Scan(&ref.ID, &ref.ClaimToken)
	if err != nil {
		h.t.Fatal(err)
	}
	return ref
}

func result(outcome domain.Outcome, at time.Time) checker.Result {
	lat := 42
	code := 200
	r := checker.Result{CheckedAt: at, Outcome: outcome, LatencyMs: &lat, StatusCode: &code}
	if outcome == domain.OutcomeDown {
		code = 503
		r.ErrorCategory, r.ErrorDetail = "http_status", "expected status 200, got 503"
	}
	return r
}

// step processes one scheduled check for the monitor in region at the next slot.
func (h *harness) step(monitorID, region string, outcome domain.Outcome) engine.Outcome {
	h.t.Helper()
	h.at = h.at.Add(30 * time.Second)
	out, err := h.eng.ProcessResult(context.Background(), h.claim(monitorID, region, h.at), result(outcome, h.at))
	if err != nil {
		h.t.Fatalf("process: %v", err)
	}
	return out
}

func TestIncidentOpensOnceAfterFailureThreshold(t *testing.T) {
	h := setup(t)
	_, _ = h.f.AlertRule(t, testutil.Box(t), 900)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{FailureThreshold: 3})

	h.step(m, "syd", domain.OutcomeUp)
	for i := 0; i < 2; i++ {
		if out := h.step(m, "syd", domain.OutcomeDown); out.OpenedIncidentID != "" {
			t.Fatalf("incident opened after %d failures; threshold is 3", i+1)
		}
	}
	out := h.step(m, "syd", domain.OutcomeDown)
	if out.OpenedIncidentID == "" {
		t.Fatal("expected incident on third consecutive failure")
	}
	for i := 0; i < 5; i++ {
		if out := h.step(m, "syd", domain.OutcomeDown); out.OpenedIncidentID != "" {
			t.Fatal("a second incident opened while one is unresolved")
		}
	}
	pool := h.f.Pool
	if n := testutil.Count(t, pool, `SELECT count(*) FROM incidents WHERE monitor_id = $1`, m); n != 1 {
		t.Fatalf("incidents = %d, want 1", n)
	}
	if n := testutil.Count(t, pool, `SELECT failure_count FROM incidents WHERE monitor_id = $1`, m); n != 8 {
		t.Fatalf("failure_count = %d, want 8 (3 to open + 5 more)", n)
	}
	if n := testutil.Count(t, pool, `SELECT count(*) FROM notification_attempts WHERE event_type = 'incident.opened'`); n != 1 {
		t.Fatalf("opened notifications = %d, want 1", n)
	}
	if n := testutil.Count(t, pool, `SELECT count(*) FROM incident_events WHERE type = 'opened'`); n != 1 {
		t.Fatalf("opened events = %d, want 1", n)
	}
}

func TestDuplicateResultIsNotCountedTwice(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{})
	h.at = h.at.Add(30 * time.Second)
	run := h.claim(m, "syd", h.at)
	res := result(domain.OutcomeDown, h.at)
	if _, err := h.eng.ProcessResult(context.Background(), run, res); err != nil {
		t.Fatal(err)
	}
	// Same run delivered again (at-least-once queue): fenced out.
	if _, err := h.eng.ProcessResult(context.Background(), run, res); !errors.Is(err, engine.ErrLeaseLost) {
		t.Fatalf("second commit err = %v, want ErrLeaseLost", err)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM check_results WHERE monitor_id = $1`, m); n != 1 {
		t.Fatalf("results = %d, want 1", n)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT consecutive_failures FROM monitor_region_state WHERE monitor_id = $1`, m); n != 1 {
		t.Fatalf("consecutive_failures = %d, want 1", n)
	}
}

func TestStaleClaimTokenIsRejected(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{})
	h.at = h.at.Add(30 * time.Second)
	run := h.claim(m, "syd", h.at)
	// Lease expired and another worker re-claimed the run with a new token.
	if _, err := h.f.Pool.Exec(context.Background(), `UPDATE scheduled_runs SET claim_token = gen_random_uuid(), attempts = 2 WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.ProcessResult(context.Background(), run, result(domain.OutcomeDown, h.at)); !errors.Is(err, engine.ErrLeaseLost) {
		t.Fatalf("err = %v, want ErrLeaseLost", err)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM check_results`); n != 0 {
		t.Fatalf("results = %d, want 0", n)
	}
}

func TestOutOfOrderResultDoesNotMoveState(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{})
	newer := h.at.Add(2 * time.Minute)
	older := h.at.Add(1 * time.Minute)
	if _, err := h.eng.ProcessResult(context.Background(), h.claim(m, "syd", newer), result(domain.OutcomeUp, newer)); err != nil {
		t.Fatal(err)
	}
	out, err := h.eng.ProcessResult(context.Background(), h.claim(m, "syd", older), result(domain.OutcomeDown, older))
	if err != nil {
		t.Fatal(err)
	}
	if out.Applied {
		t.Fatal("older result was applied to state")
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT consecutive_failures FROM monitor_region_state WHERE monitor_id = $1`, m); n != 0 {
		t.Fatalf("consecutive_failures = %d, want 0", n)
	}
	// The result is still stored for history.
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM check_results WHERE monitor_id = $1 AND NOT applied`, m); n != 1 {
		t.Fatalf("unapplied results = %d, want 1", n)
	}
}

func TestAutoResolveAfterRecoveryThreshold(t *testing.T) {
	h := setup(t)
	_, _ = h.f.AlertRule(t, testutil.Box(t), 900)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{FailureThreshold: 2, RecoveryThreshold: 2})
	h.step(m, "syd", domain.OutcomeDown)
	h.step(m, "syd", domain.OutcomeDown)
	if out := h.step(m, "syd", domain.OutcomeUp); out.ResolvedIncident != "" {
		t.Fatal("resolved after one success; threshold is 2")
	}
	if got := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM incidents WHERE recovery_state = 'recovering'`); got != 1 {
		t.Fatalf("recovering incidents = %d, want 1", got)
	}
	// A failure interrupts recovery.
	h.step(m, "syd", domain.OutcomeDown)
	if got := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM incident_events WHERE type = 'check_failed'`); got != 1 {
		t.Fatalf("check_failed events = %d, want 1", got)
	}
	h.step(m, "syd", domain.OutcomeUp)
	out := h.step(m, "syd", domain.OutcomeUp)
	if out.ResolvedIncident == "" {
		t.Fatal("expected auto-resolve after 2 consecutive successes")
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM incidents WHERE status = 'resolved' AND resolution = 'auto' AND recovery_state = 'recovered'`); n != 1 {
		t.Fatalf("auto-resolved incidents = %d, want 1", n)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM notification_attempts WHERE event_type = 'incident.resolved'`); n != 1 {
		t.Fatalf("resolved notifications = %d, want 1", n)
	}
}

func TestDegradedDoesNotOpenIncident(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{FailureThreshold: 1})
	for i := 0; i < 5; i++ {
		h.step(m, "syd", domain.OutcomeDegraded)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM incidents`); n != 0 {
		t.Fatalf("incidents = %d, want 0 for degraded checks", n)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM monitor_state WHERE status = 'degraded'`); n != 1 {
		t.Fatalf("degraded monitors = %d, want 1", n)
	}
}

func TestMultiRegionWorstOfAndRecovery(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{Regions: []string{"syd", "sin"}, FailureThreshold: 2, RecoveryThreshold: 1})
	h.step(m, "syd", domain.OutcomeUp)
	h.step(m, "sin", domain.OutcomeDown)
	out := h.step(m, "sin", domain.OutcomeDown)
	if out.OpenedIncidentID == "" {
		t.Fatal("one region confirmed down should open an incident (quorum 1)")
	}
	// syd stays up; sin recovers once (threshold 1) -> resolves.
	out = h.step(m, "sin", domain.OutcomeUp)
	if out.ResolvedIncident == "" {
		t.Fatal("incident should resolve when every region is up again")
	}
}

func TestIncidentCountsFailuresFromEveryRegion(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{Regions: []string{"syd", "sin"}, FailureThreshold: 3})
	// syd fails first but stays below the threshold; sin then crosses it.
	h.step(m, "syd", domain.OutcomeDown)
	firstSyd := h.at
	h.step(m, "syd", domain.OutcomeDown)
	h.step(m, "sin", domain.OutcomeDown)
	h.step(m, "sin", domain.OutcomeDown)
	out := h.step(m, "sin", domain.OutcomeDown)
	if out.OpenedIncidentID == "" {
		t.Fatal("sin crossing the threshold should open an incident")
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT failure_count FROM incidents WHERE id = $1`, out.OpenedIncidentID); n != 5 {
		t.Fatalf("failure_count = %d, want 5 (2 in syd + 3 in sin)", n)
	}
	var first time.Time
	if err := h.f.Pool.QueryRow(context.Background(), `SELECT first_failure_at FROM incidents WHERE id = $1`, out.OpenedIncidentID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if !first.Equal(firstSyd) {
		t.Fatalf("first_failure_at = %s, want the first syd failure at %s", first, firstSyd)
	}
}

func TestManualChecksNeverDriveState(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{FailureThreshold: 1})
	h.at = h.at.Add(time.Minute)
	ref := engine.RunRef{WorkspaceID: h.f.WorkspaceID, MonitorID: m, Region: "syd", Trigger: "manual", ScheduledAt: h.at}
	if err := h.f.Pool.QueryRow(context.Background(), `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, claim_token, lease_expires_at)
		VALUES ($1, $2, 'syd', 'manual', $3, 'running', 1, gen_random_uuid(), now() + interval '1 minute') RETURNING id, claim_token`, h.f.WorkspaceID, m, h.at).Scan(&ref.ID, &ref.ClaimToken); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.ProcessResult(context.Background(), ref, result(domain.OutcomeDown, h.at)); err != nil {
		t.Fatal(err)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM incidents`); n != 0 {
		t.Fatalf("incidents = %d, want 0 from a manual check", n)
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM check_results WHERE trigger = 'manual'`); n != 1 {
		t.Fatalf("manual results = %d, want 1 (stored for display)", n)
	}
}

func TestNotificationCooldownSuppressesRepeatOpen(t *testing.T) {
	h := setup(t)
	_, _ = h.f.AlertRule(t, testutil.Box(t), 900)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{FailureThreshold: 1, RecoveryThreshold: 1})
	h.step(m, "syd", domain.OutcomeDown) // opens #1
	h.step(m, "syd", domain.OutcomeUp)   // resolves #1
	h.step(m, "syd", domain.OutcomeDown) // opens #2 within cooldown
	pool := h.f.Pool
	if n := testutil.Count(t, pool, `SELECT count(*) FROM incidents`); n != 2 {
		t.Fatalf("incidents = %d, want 2", n)
	}
	if n := testutil.Count(t, pool, `SELECT count(*) FROM notification_attempts WHERE event_type = 'incident.opened' AND status = 'pending'`); n != 1 {
		t.Fatalf("pending opened notifications = %d, want 1", n)
	}
	if n := testutil.Count(t, pool, `SELECT count(*) FROM notification_attempts WHERE event_type = 'incident.opened' AND status = 'suppressed' AND suppressed_reason LIKE '%cooldown%'`); n != 1 {
		t.Fatalf("suppressed opened notifications = %d, want 1", n)
	}
	if n := testutil.Count(t, pool, `SELECT count(*) FROM incident_events WHERE type = 'notification_suppressed'`); n != 1 {
		t.Fatalf("suppression audit events = %d, want 1", n)
	}
}

func TestConcurrentCommitsForSameMonitorOpenOneIncident(t *testing.T) {
	h := setup(t)
	m := h.f.Monitor(t, "Checkout", testutil.MonitorOpts{Regions: []string{"syd", "sin"}, FailureThreshold: 1})
	at := h.at.Add(time.Minute)
	a, b := h.claim(m, "syd", at), h.claim(m, "sin", at)
	errs := make(chan error, 2)
	for _, r := range []engine.RunRef{a, b} {
		go func(r engine.RunRef) {
			_, err := h.eng.ProcessResult(context.Background(), r, result(domain.OutcomeDown, at))
			errs <- err
		}(r)
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := testutil.Count(t, h.f.Pool, `SELECT count(*) FROM incidents WHERE monitor_id = $1`, m); n != 1 {
		t.Fatalf("incidents = %d, want exactly 1", n)
	}
}
