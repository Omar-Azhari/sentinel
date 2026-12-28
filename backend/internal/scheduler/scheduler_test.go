package scheduler_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	"sentinel/internal/queue"
	"sentinel/internal/scheduler"
	"sentinel/internal/testutil"
)

func newScheduler(t *testing.T, backlog int64) (*scheduler.Scheduler, testutil.Fixture, *queue.Queue) {
	pool := testutil.DB(t, "scheduler")
	testutil.Reset(t, pool)
	rdb, _ := testutil.Redis(t)
	q := queue.New(rdb)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return scheduler.New(pool, q, log, nil, backlog), testutil.Workspace(t, pool, "acme"), q
}

func TestConcurrentTicksScheduleEachSlotOnce(t *testing.T) {
	s, f, q := newScheduler(t, 0)
	m := f.Monitor(t, "a", testutil.MonitorOpts{Regions: []string{"syd", "sin"}})
	off := false
	f.Monitor(t, "paused", testutil.MonitorOpts{Enabled: &off})

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Tick(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := testutil.Count(t, f.Pool, `SELECT count(*) FROM scheduled_runs WHERE monitor_id = $1`, m); n != 2 {
		t.Fatalf("runs = %d, want 2 (one per region)", n)
	}
	if n := testutil.Count(t, f.Pool, `SELECT count(*) FROM scheduled_runs r JOIN monitors m ON m.id = r.monitor_id WHERE NOT m.enabled`); n != 0 {
		t.Fatalf("paused monitor got %d runs", n)
	}
	st, err := q.Stats(context.Background(), "syd")
	if err != nil {
		t.Fatal(err)
	}
	if st.Length != 1 {
		t.Fatalf("syd stream length = %d, want 1", st.Length)
	}
	// Not due again until next_run_at.
	res, err := s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 {
		t.Fatalf("second tick created %d runs, want 0", res.Created)
	}
}

func TestMissedSlotsAreNotBackfilled(t *testing.T) {
	s, f, _ := newScheduler(t, 0)
	m := f.Monitor(t, "a", testutil.MonitorOpts{Interval: 30})
	// Simulate the scheduler being down for ten intervals.
	if _, err := f.Pool.Exec(context.Background(), `UPDATE monitors SET next_run_at = now() - interval '300 seconds' WHERE id = $1`, m); err != nil {
		t.Fatal(err)
	}
	res, err := s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 {
		t.Fatalf("created = %d, want 1 (no burst after downtime)", res.Created)
	}
	if res.Missed < 9 {
		t.Fatalf("missed = %d, want >= 9", res.Missed)
	}
	if n := testutil.Count(t, f.Pool, `SELECT count(*) FROM monitors WHERE id = $1 AND next_run_at > now()`, m); n != 1 {
		t.Fatal("next_run_at should move into the future")
	}
}

func TestBackpressureStopsScheduling(t *testing.T) {
	s, f, _ := newScheduler(t, 2)
	for i := 0; i < 3; i++ {
		m := f.Monitor(t, "m", testutil.MonitorOpts{})
		if _, err := f.Pool.Exec(context.Background(), `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at) VALUES ($1, $2, 'syd', 'manual', now())`, f.WorkspaceID, m); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Backpressure || res.Created != 0 {
		t.Fatalf("tick = %+v, want backpressure and no runs", res)
	}
}

func TestReconcileExpiredLeasesAndStaleRuns(t *testing.T) {
	s, f, q := newScheduler(t, 0)
	ctx := context.Background()
	m := f.Monitor(t, "a", testutil.MonitorOpts{Interval: 30})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Worker crashed during attempt 1 -> requeued.
	exec(`INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, claim_token, lease_expires_at)
		VALUES ($1, $2, 'syd', 'schedule', now() - interval '20 seconds', 'running', 1, gen_random_uuid(), now() - interval '10 seconds')`, f.WorkspaceID, m)
	// Crashed on the last allowed attempt -> failed.
	exec(`INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, claim_token, lease_expires_at)
		VALUES ($1, $2, 'sin', 'schedule', now() - interval '25 seconds', 'running', 3, gen_random_uuid(), now() - interval '10 seconds')`, f.WorkspaceID, m)
	// Queued but never started for more than two intervals -> abandoned.
	exec(`INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status)
		VALUES ($1, $2, 'mel', 'schedule', now() - interval '5 minutes', 'queued')`, f.WorkspaceID, m)

	r, err := s.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.LeasesExpired != 2 || r.Failed != 1 || r.Abandoned != 1 || r.Requeued != 1 {
		t.Fatalf("reconcile = %+v", r)
	}
	if n := testutil.Count(t, f.Pool, `SELECT count(*) FROM scheduled_runs WHERE status = 'queued' AND claim_token IS NULL AND enqueued_at IS NOT NULL`); n != 1 {
		t.Fatalf("requeued runs = %d, want 1", n)
	}
	st, _ := q.Stats(ctx, "syd")
	if st.Length != 1 {
		t.Fatalf("syd stream length = %d, want 1 re-dispatched message", st.Length)
	}
}
