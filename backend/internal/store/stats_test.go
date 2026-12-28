package store_test

import (
	"context"
	"math"
	"testing"
	"time"

	"sentinel/internal/store"
	"sentinel/internal/testutil"
)

// insertCheck stores one scheduled result with the given latency and outcome.
func insertCheck(t *testing.T, f testutil.Fixture, monitorID string, at time.Time, latency *int, outcome string) {
	t.Helper()
	ctx := context.Background()
	var runID string
	if err := f.Pool.QueryRow(ctx, `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status, finished_at)
		VALUES ($1, $2, 'syd', 'schedule', $3, 'completed', $3) RETURNING id`, f.WorkspaceID, monitorID, at).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Pool.Exec(ctx, `INSERT INTO check_results (run_id, workspace_id, monitor_id, region, trigger, scheduled_at, checked_at, latency_ms, outcome, applied)
		VALUES ($1, $2, $3, 'syd', 'schedule', $4, $4, $5, $6, true)`, runID, f.WorkspaceID, monitorID, at, latency, outcome); err != nil {
		t.Fatal(err)
	}
}

func ms(v int) *int { return &v }

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestWindowSummaryPercentilesAndAvailability(t *testing.T) {
	pool := testutil.DB(t, "store")
	testutil.Reset(t, pool)
	f := testutil.Workspace(t, pool, "acme")
	m := f.Monitor(t, "a", testutil.MonitorOpts{})
	other := f.Monitor(t, "b", testutil.MonitorOpts{})
	w, _ := store.ResolveWindow("1h", time.Now())
	base := w.From.Add(time.Minute)
	// Latencies 10..100 (10 samples) plus one timeout without latency.
	for i := 1; i <= 10; i++ {
		outcome := "up"
		if i == 10 {
			outcome = "degraded"
		}
		insertCheck(t, f, m, base.Add(time.Duration(i)*time.Second), ms(i*10), outcome)
	}
	insertCheck(t, f, m, base.Add(20*time.Second), nil, "down")
	insertCheck(t, f, other, base, ms(5000), "down")                 // other monitor, must not leak in
	insertCheck(t, f, m, w.From.Add(-time.Minute), ms(9999), "down") // before window

	st := store.New(pool)
	sum, err := st.WindowSummary(context.Background(), f.WorkspaceID, m, w)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Checks != 11 || sum.Up != 9 || sum.Degraded != 1 || sum.Down != 1 || sum.LatencySamples != 10 {
		t.Fatalf("counts = %+v", sum)
	}
	// percentile_cont over 10..100: p50 = 55, p95 = 95.5
	if sum.P50Ms == nil || math.Abs(*sum.P50Ms-55) > 1e-9 {
		t.Fatalf("p50 = %v, want 55", deref(sum.P50Ms))
	}
	if sum.P95Ms == nil || math.Abs(*sum.P95Ms-95.5) > 1e-9 {
		t.Fatalf("p95 = %v, want 95.5", deref(sum.P95Ms))
	}
	// Availability counts degraded as available: 10 of 11.
	if sum.Availability == nil || int(*sum.Availability*100) != 9090 {
		t.Fatalf("availability = %v, want 90.909", sum.Availability)
	}
	// A monitor created during the window expects nothing before it existed.
	exp, err := st.ExpectedChecks(context.Background(), f.WorkspaceID, m, w)
	if err != nil {
		t.Fatal(err)
	}
	if exp > 1 {
		t.Fatalf("expected checks for a new monitor = %d, want 0 or 1", exp)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE monitors SET created_at = now() - interval '3 hours', interval_seconds = 60 WHERE id = $1`, m); err != nil {
		t.Fatal(err)
	}
	exp, err = st.ExpectedChecks(context.Background(), f.WorkspaceID, m, w)
	if err != nil {
		t.Fatal(err)
	}
	if max := int(time.Since(w.From)/time.Minute) + 1; exp < max-2 || exp > max {
		t.Fatalf("expected checks = %d, want about %d (one per minute since window start)", exp, max)
	}
}

func TestEmptyWindowReportsNoData(t *testing.T) {
	pool := testutil.DB(t, "store")
	testutil.Reset(t, pool)
	f := testutil.Workspace(t, pool, "acme")
	m := f.Monitor(t, "a", testutil.MonitorOpts{})
	w, _ := store.ResolveWindow("24h", time.Now())
	sum, err := store.New(pool).WindowSummary(context.Background(), f.WorkspaceID, m, w)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Availability != nil || sum.P95Ms != nil {
		t.Fatalf("empty window should be no data, got %+v", sum)
	}
}

func TestTimesScanAsUTC(t *testing.T) {
	pool := testutil.DB(t, "store")
	var got time.Time
	if err := pool.QueryRow(context.Background(), `SELECT '2026-03-01 09:30:00+11'::timestamptz`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got.Location() != time.UTC {
		t.Fatalf("location = %v, want UTC", got.Location())
	}
	if got.Hour() != 22 || got.Day() != 28 {
		t.Fatalf("time = %v, want 2026-02-28 22:30 UTC", got)
	}
}

func TestResolveWindowAlignsToUTCBuckets(t *testing.T) {
	syd, _ := time.LoadLocation("Australia/Sydney")
	now := time.Date(2026, 4, 5, 2, 37, 0, 0, syd) // DST transition day in Sydney
	w, ok := store.ResolveWindow("24h", now)
	if !ok {
		t.Fatal("window not resolved")
	}
	if w.From.Location() != time.UTC || w.To.Sub(w.From) != 24*time.Hour {
		t.Fatalf("window = %v .. %v", w.From, w.To)
	}
	if w.To.Minute()%15 != 0 || w.To.Second() != 0 {
		t.Fatalf("window end %v not aligned to 15 minutes", w.To)
	}
	if !w.To.After(now) {
		t.Fatal("window must include now")
	}
	if _, ok := store.ResolveWindow("2y", now); ok {
		t.Fatal("unknown window accepted")
	}
}
