package notify_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"sentinel/internal/events"
	"sentinel/internal/notify"
	"sentinel/internal/testutil"
)

type fakeAdapter struct {
	mu    sync.Mutex
	err   error
	calls int
	last  notify.Target
}

func (f *fakeAdapter) Deliver(_ context.Context, t notify.Target, _, _ string, _ []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.last = t
	return f.err
}
func (f *fakeAdapter) Name() string { return "fake_webhook" }

func setup(t *testing.T) (testutil.Fixture, *notify.Notifier, *fakeAdapter, string) {
	t.Helper()
	pool := testutil.DB(t, "notify")
	testutil.Reset(t, pool)
	f := testutil.Workspace(t, pool, "acme")
	box := testutil.Box(t)
	channelID, _ := f.AlertRule(t, box, 0)
	fake := &fakeAdapter{}
	n := &notify.Notifier{Pool: pool, Box: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Pub: events.NopPublisher{},
		Local: notify.LocalOutbox{}, Webhook: fake, Email: fake, Slack: fake}
	return f, n, fake, channelID
}

func queue(t *testing.T, f testutil.Fixture, channelID string, maxAttempts int) string {
	t.Helper()
	var id string
	if err := f.Pool.QueryRow(context.Background(), `INSERT INTO notification_attempts (workspace_id, channel_id, event_type, dedupe_key, subject, body, max_attempts)
		VALUES ($1, $2, 'incident.opened', gen_random_uuid()::text, 'subject', 'body', $3) RETURNING id`, f.WorkspaceID, channelID, maxAttempts).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestLocalOutboxIsTheDefault(t *testing.T) {
	f, n, fake, ch := setup(t)
	n.LiveDelivery = true // the channel itself is still local_outbox
	id := queue(t, f, ch, 5)
	if _, err := n.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	var status, via string
	if err := f.Pool.QueryRow(context.Background(), `SELECT status, delivered_via FROM notification_attempts WHERE id = $1`, id).Scan(&status, &via); err != nil {
		t.Fatal(err)
	}
	if status != "sent" || via != "local_outbox" || fake.calls != 0 {
		t.Fatalf("status=%s via=%s external calls=%d; want sent via local_outbox and no external call", status, via, fake.calls)
	}
}

func TestLiveChannelNeedsTheOperatorSwitch(t *testing.T) {
	f, n, fake, ch := setup(t)
	if _, err := f.Pool.Exec(context.Background(), `UPDATE notification_channels SET delivery_mode = 'live' WHERE id = $1`, ch); err != nil {
		t.Fatal(err)
	}
	// NOTIFY_LIVE_DELIVERY is off: a live channel still goes to the outbox.
	queue(t, f, ch, 5)
	if _, err := n.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fake.calls != 0 {
		t.Fatalf("external adapter called %d times with live delivery disabled", fake.calls)
	}
	n.LiveDelivery = true
	queue(t, f, ch, 5)
	if _, err := n.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 || fake.last.Address != "oncall@acme.test" {
		t.Fatalf("calls=%d address=%q; want one delivery to the decrypted address", fake.calls, fake.last.Address)
	}
}

func TestFailedDeliveryRetriesWithBackoffThenGivesUp(t *testing.T) {
	f, n, fake, ch := setup(t)
	ctx := context.Background()
	if _, err := f.Pool.Exec(ctx, `UPDATE notification_channels SET delivery_mode = 'live' WHERE id = $1`, ch); err != nil {
		t.Fatal(err)
	}
	n.LiveDelivery = true
	fake.err = errors.New("connection refused")
	id := queue(t, f, ch, 2)

	if _, err := n.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	var attempts int
	var wait float64
	if err := f.Pool.QueryRow(ctx, `SELECT status, attempts, EXTRACT(EPOCH FROM next_attempt_at - now()) FROM notification_attempts WHERE id = $1`, id).
		Scan(&status, &attempts, &wait); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || attempts != 1 || wait < 5 || wait > 13 {
		t.Fatalf("after first failure: status=%s attempts=%d next in %.1fs; want pending, 1, about 10s", status, attempts, wait)
	}
	// Not due yet: a tick must not retry early.
	if _, err := n.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 {
		t.Fatalf("calls=%d; retried before the backoff elapsed", fake.calls)
	}
	if _, err := f.Pool.Exec(ctx, `UPDATE notification_attempts SET next_attempt_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var lastErr string
	if err := f.Pool.QueryRow(ctx, `SELECT status, attempts, last_error FROM notification_attempts WHERE id = $1`, id).Scan(&status, &attempts, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status != "dead" || attempts != 2 || lastErr != "connection refused" {
		t.Fatalf("after max attempts: status=%s attempts=%d err=%q; want dead after 2", status, attempts, lastErr)
	}
}

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	prev := time.Duration(0)
	for a := 1; a <= 5; a++ {
		d := notify.Backoff(a)
		base := 10 * time.Second << (a - 1)
		if d < base*8/10 || d > base*12/10 {
			t.Fatalf("Backoff(%d) = %s, want within 20%% of %s", a, d, base)
		}
		if d <= prev/2 {
			t.Fatalf("Backoff(%d) = %s did not grow from %s", a, d, prev)
		}
		prev = d
	}
	if d := notify.Backoff(40); d > 12*time.Minute {
		t.Fatalf("Backoff(40) = %s, want capped near 10m", d)
	}
}
