package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"sentinel/internal/model"
	"sentinel/internal/platform/logx"
	"sentinel/internal/queue"
	"sentinel/internal/service"
	"sentinel/internal/store"
)

// Overview -----------------------------------------------------------------

type overviewResponse struct {
	Window          store.Window           `json:"window"`
	GeneratedAt     time.Time              `json:"generated_at"`
	MonitorCounts   map[string]int         `json:"monitor_counts"`
	Incidents       *store.IncidentStats   `json:"incidents"`
	ActiveIncidents []model.Incident       `json:"active_incidents"`
	Summary         *store.Summary         `json:"summary"`
	Series          []store.SeriesPoint    `json:"series"`
	Bands           []store.IncidentBand   `json:"bands"`
	Services        []store.ServiceHealth  `json:"services"`
	Events          []model.WorkspaceEvent `json:"events"`
	ExpectedChecks  *int                   `json:"expected_checks"`
	Pipeline        *pipelineHealth        `json:"pipeline"`
	// Errors names sections that failed to load; the rest of the payload is
	// still valid so the UI can render a partial dashboard.
	Errors map[string]string `json:"errors"`
}

// pipelineHealth tells the UI whether the data it shows is fresh.
type pipelineHealth struct {
	WorkersAlive      int        `json:"workers_alive"`
	Regions           []string   `json:"regions"`
	SchedulerLastTick *time.Time `json:"scheduler_last_tick"`
	Stale             bool       `json:"stale"`
	StaleReason       string     `json:"stale_reason,omitempty"`
}

func (s *Server) pipeline(ctx context.Context) (*pipelineHealth, error) {
	hbs, err := s.Store.Heartbeats(ctx)
	if err != nil {
		return nil, err
	}
	p := &pipelineHealth{Regions: []string{}}
	seen := map[string]bool{}
	for _, h := range hbs {
		if time.Since(h.LastSeenAt) > 30*time.Second {
			continue
		}
		p.WorkersAlive++
		if !seen[h.Region] {
			seen[h.Region] = true
			p.Regions = append(p.Regions, h.Region)
		}
		if h.SchedulerLastTick != nil && (p.SchedulerLastTick == nil || h.SchedulerLastTick.After(*p.SchedulerLastTick)) {
			t := *h.SchedulerLastTick
			p.SchedulerLastTick = &t
		}
	}
	switch {
	case p.WorkersAlive == 0:
		p.Stale, p.StaleReason = true, "No check worker has reported in the last 30 seconds. Results shown may be out of date."
	case p.SchedulerLastTick == nil || time.Since(*p.SchedulerLastTick) > 30*time.Second:
		p.Stale, p.StaleReason = true, "The scheduler has not run in the last 30 seconds. New checks are not being queued."
	}
	return p, nil
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	win, err := s.window(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	out := overviewResponse{Window: win, GeneratedAt: time.Now().UTC(), Errors: map[string]string{},
		ActiveIncidents: []model.Incident{}, Series: []store.SeriesPoint{}, Bands: []store.IncidentBand{},
		Services: []store.ServiceHealth{}, Events: []model.WorkspaceEvent{}, MonitorCounts: map[string]int{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	section := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				logx.FromContext(ctx, s.Log).Error("overview section failed", "section", name, "err", err)
				mu.Lock()
				out.Errors[name] = "This section could not be loaded."
				mu.Unlock()
			}
		}()
	}
	section("monitors", func() error {
		v, err := s.Store.MonitorStatusCounts(ctx, c.ws.ID)
		mu.Lock()
		defer mu.Unlock()
		if err == nil {
			out.MonitorCounts = v
		}
		return err
	})
	section("incidents", func() error {
		st, err := s.Store.IncidentStatistics(ctx, c.ws.ID, win)
		if err != nil {
			return err
		}
		list, _, err := s.Store.ListIncidents(ctx, c.ws.ID, store.IncidentFilter{Status: "active", PageSize: 8})
		mu.Lock()
		defer mu.Unlock()
		out.Incidents = &st
		if list != nil {
			out.ActiveIncidents = list
		}
		return err
	})
	section("summary", func() error {
		sum, err := s.Store.WindowSummary(ctx, c.ws.ID, "", win)
		if err != nil {
			return err
		}
		exp, err := s.Store.ExpectedChecks(ctx, c.ws.ID, "", win)
		mu.Lock()
		defer mu.Unlock()
		out.Summary = &sum
		if err == nil {
			out.ExpectedChecks = &exp
		}
		return err
	})
	section("timeline", func() error {
		series, err := s.Store.Series(ctx, c.ws.ID, "", win)
		if err != nil {
			return err
		}
		bands, err := s.Store.IncidentBands(ctx, c.ws.ID, "", win)
		mu.Lock()
		defer mu.Unlock()
		if series != nil {
			out.Series = series
		}
		if bands != nil {
			out.Bands = bands
		}
		return err
	})
	section("services", func() error {
		v, err := s.Store.ServiceMatrix(ctx, c.ws.ID, win, s.Cfg.RawRetentionDays)
		mu.Lock()
		defer mu.Unlock()
		if v != nil {
			out.Services = v
		}
		return err
	})
	section("events", func() error {
		v, err := s.Store.Events(ctx, c.ws.ID, 0, 30)
		mu.Lock()
		defer mu.Unlock()
		if v != nil {
			out.Events = v
		}
		return err
	})
	section("pipeline", func() error {
		p, err := s.pipeline(ctx)
		mu.Lock()
		defer mu.Unlock()
		out.Pipeline = p
		return err
	})
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	after, err := intParam(r, "after", 0, 0, 1<<62)
	if err != nil {
		return err
	}
	limit, err := intParam(r, "limit", 50, 1, 200)
	if err != nil {
		return err
	}
	evs, err := s.Store.Events(r.Context(), c.ws.ID, int64(after), limit)
	if err != nil {
		return err
	}
	if evs == nil {
		evs = []model.WorkspaceEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": evs})
	return nil
}

// Workspace, members, audit ---------------------------------------------------

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	writeJSON(w, http.StatusOK, map[string]any{"workspace": c.ws, "role": c.role, "regions": s.Cfg.Regions,
		"min_interval_seconds": s.Cfg.MinIntervalSeconds, "max_monitors": s.Cfg.MaxMonitorsPerWorkspace,
		"raw_retention_days": s.Cfg.RawRetentionDays, "demo_mode": s.Cfg.DemoMode, "live_notifications": s.Cfg.NotifyLiveDelivery})
	return nil
}

type settingsRequest struct {
	Name            *string `json:"name"`
	DisplayTimezone *string `json:"display_timezone"`
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in settingsRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Workspaces.UpdateSettings(r.Context(), c.actor(), in.Name, in.DisplayTimezone); err != nil {
		return err
	}
	ws, role, err := s.Store.WorkspaceForMember(r.Context(), c.ws.Slug, c.user.ID)
	if err != nil {
		return err
	}
	c.ws, c.role = ws, role
	return s.handleWorkspace(w, r, c)
}

func (s *Server) handleMembers(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	ms, err := s.Store.Members(r.Context(), c.ws.ID)
	if err != nil {
		return err
	}
	if ms == nil {
		ms = []model.Member{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": ms})
	return nil
}

type roleRequest struct {
	Role string `json:"role"`
}

func (s *Server) handleSetRole(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	uid, err := pathID(r, "uid")
	if err != nil {
		return err
	}
	var in roleRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Workspaces.SetRole(r.Context(), c.actor(), uid, model.Role(in.Role)); err != nil {
		return err
	}
	return s.handleMembers(w, r, c)
}

func (s *Server) handleAuditLog(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	limit, err := intParam(r, "limit", 100, 1, 500)
	if err != nil {
		return err
	}
	entries, err := s.Store.AuditLog(r.Context(), c.ws.ID, limit)
	if err != nil {
		return err
	}
	if entries == nil {
		entries = []model.AuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": entries})
	return nil
}

// System status: queue depth per region, workers, runs, dead letters.
func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	ctx := r.Context()
	out := map[string]any{"generated_at": time.Now().UTC(), "sse_clients": s.Hub.Count()}
	errs := map[string]string{}
	queues := []queue.Stats{}
	for _, region := range s.Cfg.Regions {
		st, err := s.Queue.Stats(ctx, region)
		if err != nil {
			errs["queue"] = "Redis is unreachable: " + err.Error()
			break
		}
		queues = append(queues, st)
	}
	out["queues"] = queues
	if hbs, err := s.Store.Heartbeats(ctx); err == nil {
		if hbs == nil {
			hbs = []model.WorkerHeartbeat{}
		}
		out["workers"] = hbs
	} else {
		errs["workers"] = "unavailable"
	}
	if rc, err := s.Store.RunCounts(ctx); err == nil {
		out["runs"] = rc
	} else {
		errs["runs"] = "unavailable"
	}
	if pr, err := s.Store.ProblemRuns(ctx, c.ws.ID, 50); err == nil {
		if pr == nil {
			pr = []store.ProblemRun{}
		}
		out["problem_runs"] = pr
	} else {
		errs["problem_runs"] = "unavailable"
	}
	if p, err := s.pipeline(ctx); err == nil {
		out["pipeline"] = p
	}
	out["errors"] = errs
	writeJSON(w, http.StatusOK, out)
	return nil
}

// Alert rules and channels -------------------------------------------------------

func (s *Server) handleListRules(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	rules, err := s.Store.Rules(r.Context(), c.ws.ID)
	if err != nil {
		return err
	}
	chs, err := s.Store.Channels(r.Context(), c.ws.ID)
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []model.AlertRule{}
	}
	if chs == nil {
		chs = []model.Channel{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "channels": chs, "live_delivery_enabled": s.Cfg.NotifyLiveDelivery})
	return nil
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in service.RuleInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := checkRuleIDs(in); err != nil {
		return err
	}
	id, err := s.Alerts.CreateRule(r.Context(), c.actor(), in)
	if err != nil {
		return err
	}
	rule, err := s.Store.Rule(r.Context(), c.ws.ID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, rule)
	return nil
}

func checkRuleIDs(in service.RuleInput) error {
	if in.ChannelID != nil && !uuidRe.MatchString(*in.ChannelID) {
		return bad("channel_id must be a channel id.")
	}
	if in.ServiceID != nil && *in.ServiceID != "" && !uuidRe.MatchString(*in.ServiceID) {
		return bad("service_id must be a service id or empty.")
	}
	return nil
}

func (s *Server) handleUpdateRule(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.RuleInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := checkRuleIDs(in); err != nil {
		return err
	}
	if err := s.Alerts.UpdateRule(r.Context(), c.actor(), id, in); err != nil {
		return err
	}
	rule, err := s.Store.Rule(r.Context(), c.ws.ID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, rule)
	return nil
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Alerts.DeleteRule(r.Context(), c.actor(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in service.ChannelInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	id, err := s.Alerts.CreateChannel(r.Context(), c.actor(), in)
	if err != nil {
		return err
	}
	ch, err := s.Store.Channel(r.Context(), nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, ch)
	return nil
}

func (s *Server) handleUpdateChannel(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.ChannelInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Alerts.UpdateChannel(r.Context(), c.actor(), id, in); err != nil {
		return err
	}
	ch, err := s.Store.Channel(r.Context(), nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, ch)
	return nil
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Alerts.DeleteChannel(r.Context(), c.actor(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleTestChannel(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Limiter.Allow(r.Context(), "channel-test", id, 3, time.Minute); err != nil {
		return err
	}
	nid, err := s.Alerts.TestChannel(r.Context(), c.actor(), id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"notification_id": nid})
	return nil
}
