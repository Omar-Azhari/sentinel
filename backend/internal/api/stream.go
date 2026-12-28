package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"sentinel/internal/events"
)

const (
	maxStreamsPerUser = 6
	replayLimit       = 200
	heartbeatEvery    = 15 * time.Second
	revalidateEvery   = 60 * time.Second
)

// handleStream is a Server-Sent Events feed for one workspace.
//
// Reconnect strategy: every persisted event carries its database id as the
// SSE id. Browsers resend it as Last-Event-ID on reconnect and the server
// replays what was missed from Postgres (up to replayLimit; beyond that it
// sends "resync" and the client refetches). A "retry: 3000" hint sets the
// reconnect delay. If the stream cannot be established the client falls back
// to polling the REST endpoints (see web/src/lib/live.ts).
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming unsupported")
	}
	s.sseMu.Lock()
	if s.ssePerUser[c.user.ID] >= maxStreamsPerUser {
		s.sseMu.Unlock()
		return &rateLimited{retryAfter: 10 * time.Second}
	}
	s.ssePerUser[c.user.ID]++
	s.sseMu.Unlock()
	s.sseGauge.Add(1)
	defer func() {
		s.sseMu.Lock()
		s.ssePerUser[c.user.ID]--
		if s.ssePerUser[c.user.ID] <= 0 {
			delete(s.ssePerUser, c.user.ID)
		}
		s.sseMu.Unlock()
		s.sseGauge.Add(-1)
	}()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	// Subscribe before replaying so nothing published during replay is lost;
	// duplicates are filtered by id.
	ch, unsubscribe := s.Hub.Subscribe(c.ws.ID)
	defer unsubscribe()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")

	var lastID int64
	lastHeader := r.Header.Get("Last-Event-ID")
	if lastHeader == "" {
		lastHeader = r.URL.Query().Get("last_event_id")
	}
	if v, err := strconv.ParseInt(lastHeader, 10, 64); err == nil && v > 0 {
		lastID = v
		missed, err := s.Store.Events(r.Context(), c.ws.ID, lastID, replayLimit+1)
		if err != nil {
			return nil // headers already sent; client will reconnect
		}
		if len(missed) > replayLimit {
			writeSSE(w, 0, "resync", map[string]string{"reason": "too many missed events"})
			missed = missed[:replayLimit]
		}
		for _, e := range missed {
			writeSSE(w, e.ID, "", e)
			lastID = e.ID
		}
	}
	writeSSE(w, 0, "ready", map[string]any{"last_event_id": lastID, "server_time": time.Now().UTC()})
	flusher.Flush()

	heartbeat := time.NewTicker(heartbeatEvery)
	defer heartbeat.Stop()
	revalidate := time.NewTicker(revalidateEvery)
	defer revalidate.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if ev.ID != 0 && ev.ID <= lastID {
				continue
			}
			writeSSE(w, ev.ID, "", toWire(ev))
			if ev.ID != 0 {
				lastID = ev.ID
			}
			flusher.Flush()
		case <-heartbeat.C:
			fmt.Fprintf(w, ": keepalive %d\n\n", time.Now().Unix())
			flusher.Flush()
		case <-revalidate.C:
			// End the stream if the session expired or membership was removed.
			if _, _, err := s.Store.SessionByToken(r.Context(), hashTokenFromRequest(r)); err != nil {
				writeSSE(w, 0, "session_expired", map[string]string{})
				flusher.Flush()
				return nil
			}
			if _, _, err := s.Store.WorkspaceForMember(r.Context(), c.ws.Slug, c.user.ID); err != nil {
				return nil
			}
		}
	}
}

// toWire gives live events the same JSON shape as persisted workspace events.
func toWire(ev events.Event) map[string]any {
	out := map[string]any{"id": ev.ID, "workspace_id": ev.WorkspaceID, "at": ev.At, "kind": ev.Kind, "severity": ev.Severity,
		"summary": ev.Summary, "data": ev.Data, "ephemeral": ev.Ephemeral}
	if ev.SubjectType != "" {
		out["subject_type"] = ev.SubjectType
	}
	if ev.SubjectID != "" {
		out["subject_id"] = ev.SubjectID
	}
	return out
}

func writeSSE(w http.ResponseWriter, id int64, event string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if id > 0 {
		fmt.Fprintf(w, "id: %d\n", id)
	}
	if event != "" {
		fmt.Fprintf(w, "event: %s\n", event)
	}
	fmt.Fprintf(w, "data: %s\n\n", b)
}

func hashTokenFromRequest(r *http.Request) []byte {
	ck, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	return hashToken(ck.Value)
}
