// Package events records workspace activity in Postgres and fans live
// notifications out to API processes through Redis pub/sub. Persisted events
// have ids that double as SSE event ids, so a reconnecting browser can replay
// what it missed from Postgres. Ephemeral events (check.completed) are not
// stored; clients refetch state when they see one.
package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"sentinel/internal/platform/db"
	"sentinel/internal/platform/redisx"
)

type Event struct {
	ID          int64          `json:"id,omitempty"`
	WorkspaceID string         `json:"workspace_id"`
	Kind        string         `json:"kind"`
	At          time.Time      `json:"at"`
	Severity    string         `json:"severity"`
	Summary     string         `json:"summary"`
	SubjectType string         `json:"subject_type,omitempty"`
	SubjectID   string         `json:"subject_id,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
	Ephemeral   bool           `json:"ephemeral,omitempty"`
}

// Record inserts a persisted event and fills in its ID and timestamp.
func Record(ctx context.Context, q db.Querier, ev *Event) error {
	if ev.Severity == "" {
		ev.Severity = "info"
	}
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return err
	}
	if ev.Data == nil {
		data = []byte("{}")
	}
	var subjectID any
	if ev.SubjectID != "" {
		subjectID = ev.SubjectID
	}
	var subjectType any
	if ev.SubjectType != "" {
		subjectType = ev.SubjectType
	}
	return q.QueryRow(ctx, `INSERT INTO workspace_events (workspace_id, kind, severity, subject_type, subject_id, summary, data)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, at`,
		ev.WorkspaceID, ev.Kind, ev.Severity, subjectType, subjectID, ev.Summary, data).Scan(&ev.ID, &ev.At)
}

type Publisher interface {
	Publish(ctx context.Context, evs ...Event)
}

type RedisPublisher struct {
	RDB *redis.Client
	Log *slog.Logger
}

// Publish is best effort: Postgres already holds persisted events, so a
// missed publish only delays the browser until its next poll or reconnect.
func (p *RedisPublisher) Publish(ctx context.Context, evs ...Event) {
	for _, ev := range evs {
		b, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		if err := p.RDB.Publish(ctx, redisx.EventsChannel, b).Err(); err != nil && p.Log != nil {
			p.Log.Warn("event publish failed", "err", err, "kind", ev.Kind)
		}
	}
}

type NopPublisher struct{}

func (NopPublisher) Publish(context.Context, ...Event) {}

// Hub keeps SSE subscribers per workspace inside one API process.
type Hub struct {
	mu      sync.RWMutex
	clients map[string]map[chan Event]struct{}
	log     *slog.Logger
	count   int
}

func NewHub(log *slog.Logger) *Hub {
	return &Hub{clients: map[string]map[chan Event]struct{}{}, log: log}
}

// Subscribe registers a buffered channel for a workspace; call the returned
// function to unsubscribe.
func (h *Hub) Subscribe(workspaceID string) (chan Event, func()) {
	ch := make(chan Event, 64)
	h.mu.Lock()
	if h.clients[workspaceID] == nil {
		h.clients[workspaceID] = map[chan Event]struct{}{}
	}
	h.clients[workspaceID][ch] = struct{}{}
	h.count++
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.clients[workspaceID][ch]; ok {
			delete(h.clients[workspaceID], ch)
			close(ch)
			h.count--
		}
		h.mu.Unlock()
	}
}

func (h *Hub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.count
}

// Broadcast delivers to every subscriber of the event's workspace. Slow
// subscribers are skipped rather than blocking; they recover via replay.
func (h *Hub) Broadcast(ev Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.clients[ev.WorkspaceID] {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Run subscribes to Redis and broadcasts until ctx is cancelled, reconnecting
// with backoff if Redis drops.
func (h *Hub) Run(ctx context.Context, rdb *redis.Client) {
	backoff := time.Second
	for ctx.Err() == nil {
		sub := rdb.Subscribe(ctx, redisx.EventsChannel)
		if _, err := sub.Receive(ctx); err != nil {
			_ = sub.Close()
			h.log.Warn("event subscription failed; retrying", "err", err, "backoff", backoff.String())
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		ch := sub.Channel()
	loop:
		for {
			select {
			case <-ctx.Done():
				_ = sub.Close()
				return
			case msg, ok := <-ch:
				if !ok {
					break loop
				}
				var ev Event
				if err := json.Unmarshal([]byte(msg.Payload), &ev); err == nil {
					h.Broadcast(ev)
				}
			}
		}
		_ = sub.Close()
	}
}
