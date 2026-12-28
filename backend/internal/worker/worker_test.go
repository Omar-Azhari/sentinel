package worker_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"sentinel/internal/checker"
	"sentinel/internal/engine"
	"sentinel/internal/events"
	"sentinel/internal/netguard"
	"sentinel/internal/queue"
	"sentinel/internal/scheduler"
	"sentinel/internal/testutil"
	"sentinel/internal/worker"
)

type env struct {
	t     *testing.T
	f     testutil.Fixture
	q     *queue.Queue
	sched *scheduler.Scheduler
	eng   *engine.Engine
	chk   *checker.Checker
	log   *slog.Logger
	hits  *atomic.Int64
	url   string
}

func newEnv(t *testing.T) *env {
	pool := testutil.DB(t, "worker")
	testutil.Reset(t, pool)
	rdb, _ := testutil.Redis(t)
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	u, _ := url.Parse(ts.URL)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	q := queue.New(rdb)
	return &env{t: t, f: testutil.Workspace(t, pool, "acme"), q: q, sched: scheduler.New(pool, q, log, nil, 0),
		eng: &engine.Engine{Pool: pool, Pub: events.NopPublisher{}}, chk: checker.New(netguard.NewPolicy([]string{u.Host})),
		log: log, hits: &hits, url: ts.URL + "/health"}
}

func (e *env) worker(id string) *worker.Worker {
	return worker.New(id, "syd", 4, 2*time.Second, e.f.Pool, e.q, e.eng, e.chk, testutil.Box(e.t), e.log, nil)
}

// run starts w and returns a stop function that waits for it to drain.
func (e *env) run(w *worker.Worker) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = w.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func (e *env) waitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s", what)
}

func TestDuplicateDeliveriesExecuteOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.f.Monitor(t, "a", testutil.MonitorOpts{URL: e.url})
	if res, err := e.sched.Tick(ctx); err != nil || res.Created != 1 {
		t.Fatalf("tick = %+v, %v", res, err)
	}
	var runID string
	if err := e.f.Pool.QueryRow(ctx, `SELECT id FROM scheduled_runs WHERE monitor_id = $1`, m).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ { // at-least-once redelivery
		if err := e.q.Enqueue(ctx, "syd", runID); err != nil {
			t.Fatal(err)
		}
	}
	w := e.worker("w1")
	stop := e.run(w)
	defer stop()
	e.waitFor("all deliveries handled", func() bool {
		st, _ := e.q.Stats(ctx, "syd")
		p, d := w.Stats()
		return st.Pending == 0 && p == 1 && d == 3
	})
	if n := testutil.Count(t, e.f.Pool, `SELECT count(*) FROM check_results WHERE run_id = $1`, runID); n != 1 {
		t.Fatalf("results = %d, want 1", n)
	}
	if got := e.hits.Load(); got != 1 {
		t.Fatalf("target hit %d times, want 1", got)
	}
}

func TestCrashedWorkerRunIsRecoveredByReconcilerAndAnotherWorker(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.f.Monitor(t, "a", testutil.MonitorOpts{URL: e.url})
	if _, err := e.sched.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.q.Ensure(ctx, "syd"); err != nil {
		t.Fatal(err)
	}
	// A worker "dead" receives the message and claims the run, then crashes:
	// the run is left running with a lease and the message unacknowledged.
	msgs, err := e.q.Read(ctx, "syd", "dead", 10, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("read = %v, %v", msgs, err)
	}
	if _, err := e.f.Pool.Exec(ctx, `UPDATE scheduled_runs SET status = 'running', attempts = 1, claim_token = gen_random_uuid(),
		claimed_by = 'dead', lease_expires_at = now() - interval '5 seconds' WHERE monitor_id = $1`, m); err != nil {
		t.Fatal(err)
	}
	r, err := e.sched.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.LeasesExpired != 1 || r.Requeued != 1 {
		t.Fatalf("reconcile = %+v", r)
	}
	w := e.worker("w2")
	stop := e.run(w)
	defer stop()
	e.waitFor("run completed by w2", func() bool {
		return testutil.Count(t, e.f.Pool, `SELECT count(*) FROM scheduled_runs WHERE monitor_id = $1 AND status = 'completed' AND attempts = 2 AND claimed_by = 'w2'`, m) == 1
	})
	if n := testutil.Count(t, e.f.Pool, `SELECT count(*) FROM check_results WHERE monitor_id = $1`, m); n != 1 {
		t.Fatalf("results = %d, want 1", n)
	}
}

func TestRestartedWorkerReplaysItsOwnPendingMessages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.f.Monitor(t, "a", testutil.MonitorOpts{URL: e.url})
	if _, err := e.sched.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.q.Ensure(ctx, "syd"); err != nil {
		t.Fatal(err)
	}
	// w1 received the message but the process died before claiming it.
	if msgs, err := e.q.Read(ctx, "syd", "w1", 10, 0); err != nil || len(msgs) != 1 {
		t.Fatalf("read = %v, %v", msgs, err)
	}
	w := e.worker("w1") // same consumer name after restart
	stop := e.run(w)
	defer stop()
	e.waitFor("replayed run completed", func() bool {
		return testutil.Count(t, e.f.Pool, `SELECT count(*) FROM scheduled_runs WHERE monitor_id = $1 AND status = 'completed'`, m) == 1
	})
	st, _ := e.q.Stats(ctx, "syd")
	if st.Pending != 0 {
		t.Fatalf("pending = %d, want 0", st.Pending)
	}
}

func TestPausedMonitorRunIsAbandonedNotChecked(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.f.Monitor(t, "a", testutil.MonitorOpts{URL: e.url})
	if _, err := e.sched.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.f.Pool.Exec(ctx, `UPDATE monitors SET enabled = false, paused_at = now() WHERE id = $1`, m); err != nil {
		t.Fatal(err)
	}
	w := e.worker("w1")
	stop := e.run(w)
	defer stop()
	e.waitFor("run abandoned", func() bool {
		return testutil.Count(t, e.f.Pool, `SELECT count(*) FROM scheduled_runs WHERE monitor_id = $1 AND status = 'abandoned'`, m) == 1
	})
	if e.hits.Load() != 0 {
		t.Fatal("paused monitor's target was requested")
	}
}
