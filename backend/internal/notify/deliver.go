package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/smtp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/events"
	"sentinel/internal/netguard"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/platform/secretbox"
)

// Target is a decrypted channel destination.
type Target struct {
	ChannelID string
	Type      string // email | webhook | slack
	Address   string // email address or URL
}

// Adapter delivers one message. Implementations must be safe for concurrent use.
type Adapter interface {
	Deliver(ctx context.Context, t Target, subject, body string, payload []byte) error
	Name() string
}

// LocalOutbox is the default adapter: the rendered message is already durable
// in notification_attempts, so "delivery" marks it sent and the UI shows it
// as a preview. Nothing leaves the machine.
type LocalOutbox struct{}

func (LocalOutbox) Name() string { return "local_outbox" }
func (LocalOutbox) Deliver(context.Context, Target, string, string, []byte) error {
	return nil
}

// Webhook posts the JSON payload with an HMAC-SHA256 signature header. The
// HTTP client uses the same egress policy as monitor checks.
type Webhook struct {
	Client     *http.Client
	SigningKey string
	Slack      bool
}

func (w Webhook) Name() string {
	if w.Slack {
		return "slack_webhook"
	}
	return "webhook"
}

func (w Webhook) Deliver(ctx context.Context, t Target, subject, body string, payload []byte) error {
	data := payload
	if w.Slack {
		data, _ = json.Marshal(map[string]any{"text": "*" + subject + "*\n" + body})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.Address, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Sentinel-Notifier/1.0")
	if w.SigningKey != "" && !w.Slack {
		mac := hmac.New(sha256.New, []byte(w.SigningKey))
		mac.Write(data)
		req.Header.Set("X-Sentinel-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := w.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("webhook responded HTTP %d", resp.StatusCode)
	}
	return nil
}

// SMTP sends plain-text mail without authentication, intended for a local
// sandbox such as Mailpit. Configure SMTP_ADDR to opt in.
type SMTP struct {
	Addr string
	From string
}

func (SMTP) Name() string { return "smtp" }

func (s SMTP) Deliver(ctx context.Context, t Target, subject, body string, _ []byte) error {
	if strings.ContainsAny(t.Address, "\r\n") || strings.ContainsAny(subject, "\r\n") {
		return errors.New("header injection rejected")
	}
	msg := "From: " + s.From + "\r\nTo: " + t.Address + "\r\nSubject: " + subject +
		"\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + strings.ReplaceAll(body, "\n", "\r\n")
	done := make(chan error, 1)
	go func() { done <- smtp.SendMail(s.Addr, nil, s.From, []string{t.Address}, []byte(msg)) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Notifier delivers pending outbox rows with exponential backoff.
type Notifier struct {
	Pool         *pgxpool.Pool
	Box          *secretbox.Box
	Log          *slog.Logger
	Pub          events.Publisher
	LiveDelivery bool
	Email        Adapter
	Webhook      Adapter
	Slack        Adapter
	Local        Adapter

	sent, failed *metrics.Counter
}

func NewNotifier(pool *pgxpool.Pool, box *secretbox.Box, log *slog.Logger, pub events.Publisher, reg *metrics.Registry,
	live bool, policy *netguard.Policy, smtpAddr, smtpFrom, signingKey string) *Notifier {
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{Proxy: nil, DialContext: policy.DialContext(5 * time.Second),
			TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	n := &Notifier{Pool: pool, Box: box, Log: log, Pub: pub, LiveDelivery: live, Local: LocalOutbox{},
		Webhook: Webhook{Client: client, SigningKey: signingKey}, Slack: Webhook{Client: client, Slack: true}}
	if smtpAddr != "" {
		n.Email = SMTP{Addr: smtpAddr, From: smtpFrom}
	}
	if reg != nil {
		n.sent = reg.Counter("sentinel_notifications_sent_total", "Notifications delivered", "via")
		n.failed = reg.Counter("sentinel_notifications_failed_total", "Notification delivery failures", "via")
	}
	return n
}

func (n *Notifier) Run(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		if _, err := n.Tick(ctx); err != nil && ctx.Err() == nil {
			n.Log.Error("notifier tick failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type pending struct {
	id, workspaceID, eventType, subject, body string
	channelID, incidentID                     *string
	payload                                   []byte
	attempts, maxAttempts                     int
}

// Tick claims up to 20 due rows with a 60 s lease (so a crashed notifier's
// rows become due again), delivers them and records the outcome.
func (n *Notifier) Tick(ctx context.Context) (int, error) {
	rows, err := n.Pool.Query(ctx, `
		UPDATE notification_attempts SET attempts = attempts + 1, next_attempt_at = now() + interval '60 seconds'
		WHERE id IN (SELECT id FROM notification_attempts WHERE status = 'pending' AND next_attempt_at <= now()
		             ORDER BY next_attempt_at LIMIT 20 FOR UPDATE SKIP LOCKED)
		RETURNING id, workspace_id, channel_id, incident_id, event_type, subject, body, payload, attempts, max_attempts`)
	if err != nil {
		return 0, err
	}
	var batch []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.workspaceID, &p.channelID, &p.incidentID, &p.eventType, &p.subject, &p.body, &p.payload, &p.attempts, &p.maxAttempts); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, p := range batch {
		n.deliverOne(ctx, p)
	}
	return len(batch), nil
}

func (n *Notifier) deliverOne(ctx context.Context, p pending) {
	if p.channelID == nil {
		n.finish(ctx, p, "dead", "", "channel was deleted")
		return
	}
	var (
		chType, chName, mode string
		enabled              bool
		secret               []byte
	)
	err := n.Pool.QueryRow(ctx, `SELECT type, name, delivery_mode, enabled, secret_enc FROM notification_channels WHERE id = $1`,
		*p.channelID).Scan(&chType, &chName, &mode, &enabled, &secret)
	if err != nil || !enabled {
		n.finish(ctx, p, "dead", "", "channel missing or disabled")
		return
	}
	adapter := n.Local
	if mode == "live" && n.LiveDelivery {
		switch chType {
		case "email":
			adapter = n.Email
		case "webhook":
			adapter = n.Webhook
		case "slack":
			adapter = n.Slack
		}
	}
	if adapter == nil {
		n.retryOrDead(ctx, p, "live delivery requested but adapter is not configured (set SMTP_ADDR)")
		return
	}
	addr, err := n.Box.Open(secret, []byte(*p.channelID))
	if err != nil {
		n.finish(ctx, p, "dead", "", "channel secret could not be decrypted")
		return
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = adapter.Deliver(dctx, Target{ChannelID: *p.channelID, Type: chType, Address: string(addr)}, p.subject, p.body, p.payload)
	cancel()
	if err != nil {
		if n.failed != nil {
			n.failed.Inc(adapter.Name())
		}
		n.Log.Warn("notification delivery failed", "notification_id", p.id, "via", adapter.Name(), "attempt", p.attempts, "err", err)
		n.retryOrDead(ctx, p, truncate(err.Error()))
		return
	}
	if n.sent != nil {
		n.sent.Inc(adapter.Name())
	}
	n.finish(ctx, p, "sent", adapter.Name(), "")
	if p.incidentID != nil {
		_, _ = n.Pool.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, type, body, data)
			VALUES ($1, $2, 'system', 'notification_sent', $3, $4)`,
			*p.incidentID, p.workspaceID, fmt.Sprintf("Notified %s via %s", chName, deliveryLabel(adapter.Name())),
			mustJSON(map[string]any{"notification_id": p.id, "channel_id": *p.channelID, "event": p.eventType}))
	}
	ev := events.Event{WorkspaceID: p.workspaceID, Kind: "notification.sent", Severity: "info",
		Summary: fmt.Sprintf("%s → %s", p.subject, chName), SubjectType: "notification", SubjectID: p.id}
	if err := events.Record(ctx, n.Pool, &ev); err == nil {
		n.Pub.Publish(ctx, ev)
	}
}

func (n *Notifier) retryOrDead(ctx context.Context, p pending, msg string) {
	if p.attempts >= p.maxAttempts {
		n.finish(ctx, p, "dead", "", msg)
		return
	}
	_, err := n.Pool.Exec(ctx, `UPDATE notification_attempts SET status = 'pending', last_error = $2,
		next_attempt_at = now() + make_interval(secs => $3) WHERE id = $1`, p.id, msg, Backoff(p.attempts).Seconds())
	if err != nil {
		n.Log.Error("notification retry update failed", "err", err)
	}
}

func (n *Notifier) finish(ctx context.Context, p pending, status, via, msg string) {
	var lastErr, deliveredVia any
	if msg != "" {
		lastErr = msg
	}
	if via != "" {
		deliveredVia = via
	}
	_, err := n.Pool.Exec(ctx, `UPDATE notification_attempts SET status = $2, delivered_via = $3, last_error = COALESCE($4, last_error),
		sent_at = CASE WHEN $2 = 'sent' THEN now() ELSE sent_at END WHERE id = $1`, p.id, status, deliveredVia, lastErr)
	if err != nil {
		n.Log.Error("notification finish update failed", "err", err)
	}
}

// Backoff returns 10s, 20s, 40s ... capped at 10 minutes, with ±20% jitter.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := 10 * time.Second << (attempt - 1)
	if d > 10*time.Minute || d <= 0 {
		d = 10 * time.Minute
	}
	jitter := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(d) * jitter)
}

func truncate(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

// deliveryLabel describes how a notification left Sentinel, in words for the
// incident timeline.
func deliveryLabel(adapter string) string {
	if adapter == "local_outbox" {
		return "the local outbox (not delivered externally)"
	}
	return adapter
}
