package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"sentinel/internal/store"
)

// Demo controls exist only when DEMO_MODE=true (never in production; config
// refuses that combination). They drive the controlled target service, whose
// address comes from operator configuration, never from request input.

var demoClient = &http.Client{Timeout: 3 * time.Second}

var targetModes = []string{"healthy", "slow", "failing", "timeout", "flapping"}

func (s *Server) demoEnabled() error {
	if !s.Cfg.DemoMode || s.Cfg.IsProduction() || s.Cfg.TargetControlURL == "" {
		return store.ErrNotFound
	}
	return nil
}

func (s *Server) handleDemoTargetState(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	if err := s.demoEnabled(); err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, s.Cfg.TargetControlURL+"/control", nil)
	req.Header.Set("Authorization", "Bearer "+s.Cfg.TargetControlToken)
	resp, err := demoClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: demo target unreachable", errServiceUnavailable)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
	return nil
}

type demoModeRequest struct {
	Service string `json:"service"`
	Mode    string `json:"mode"`
}

func (s *Server) handleDemoSetMode(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	if err := s.demoEnabled(); err != nil {
		return err
	}
	var in demoModeRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if !slices.Contains(targetModes, in.Mode) {
		return bad("mode must be one of %v.", targetModes)
	}
	if !slugRe.MatchString(in.Service) {
		return bad("service is invalid.")
	}
	b, _ := json.Marshal(in)
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, s.Cfg.TargetControlURL+"/control", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+s.Cfg.TargetControlToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := demoClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: demo target unreachable", errServiceUnavailable)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return bad("Target rejected the change: %s", string(bytes.TrimSpace(body)))
	}
	_ = s.Store.Audit(r.Context(), nil, c.actor().AuditInput("demo.target_mode", map[string]any{"service": in.Service, "mode": in.Mode}))
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
	return nil
}

// handleDemoDuplicates re-sends the stream messages for recently completed
// runs, simulating at-least-once redelivery. Workers must drop them without
// recording a second result; the duplicates counter on the System page
// shows how many were dropped.
func (s *Server) handleDemoDuplicates(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	if err := s.demoEnabled(); err != nil {
		return err
	}
	if err := s.Limiter.Allow(r.Context(), "demo-dup", c.ws.ID, 5, time.Minute); err != nil {
		return err
	}
	runs, err := s.Store.RecentCompletedRuns(r.Context(), c.ws.ID, 10)
	if err != nil {
		return err
	}
	sent := 0
	for _, run := range runs {
		for i := 0; i < 2; i++ {
			if err := s.Queue.Enqueue(r.Context(), run[1], run[0]); err != nil {
				return fmt.Errorf("%w: %v", errServiceUnavailable, err)
			}
			sent++
		}
	}
	_ = s.Store.Audit(r.Context(), nil, c.actor().AuditInput("demo.duplicate_jobs", map[string]any{"runs": len(runs), "messages": sent}))
	writeJSON(w, http.StatusAccepted, map[string]int{"runs": len(runs), "messages_sent": sent})
	return nil
}
