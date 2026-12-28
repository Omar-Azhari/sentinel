package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"sentinel/internal/model"
	"sentinel/internal/netguard"
	"sentinel/internal/service"
	"sentinel/internal/store"
)

type page[T any] struct {
	Items    []T `json:"items"`
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}

func (s *Server) handleListMonitors(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	q := r.URL.Query()
	status, err := oneOf(r, "status", "up", "degraded", "down", "unknown", "paused")
	if err != nil {
		return err
	}
	sort, err := oneOf(r, "sort", "name", "status", "p95", "uptime", "last_check", "interval")
	if err != nil {
		return err
	}
	svc, err := optionalUUID(q.Get("service"))
	if err != nil {
		return err
	}
	pg, err := intParam(r, "page", 1, 1, 10000)
	if err != nil {
		return err
	}
	size, err := intParam(r, "page_size", 25, 1, 100)
	if err != nil {
		return err
	}
	query := strings.TrimSpace(q.Get("q"))
	if len(query) > 100 {
		return bad("q must be at most 100 characters.")
	}
	items, total, err := s.Store.ListMonitors(r.Context(), c.ws.ID, store.MonitorFilter{Query: query, Status: status, ServiceID: svc,
		Sort: sort, Desc: q.Get("dir") == "desc", Page: pg, PageSize: size})
	if err != nil {
		return err
	}
	if items == nil {
		items = []store.MonitorListItem{}
	}
	writeJSON(w, http.StatusOK, page[store.MonitorListItem]{Items: items, Total: total, Page: pg, PageSize: size})
	return nil
}

type monitorDetail struct {
	Monitor model.Monitor       `json:"monitor"`
	State   model.MonitorState  `json:"state"`
	Regions []model.RegionState `json:"regions"`
	Status  string              `json:"status"`
}

func (s *Server) loadMonitorDetail(r *http.Request, c *reqCtx, id string) (monitorDetail, error) {
	m, err := s.Store.Monitor(r.Context(), c.ws.ID, id)
	if err != nil {
		return monitorDetail{}, err
	}
	st, regions, err := s.Store.MonitorState(r.Context(), m.ID)
	if err != nil {
		return monitorDetail{}, err
	}
	if regions == nil {
		regions = []model.RegionState{}
	}
	status := st.Status
	if !m.Enabled {
		status = "paused"
	}
	return monitorDetail{Monitor: m, State: st, Regions: regions, Status: status}, nil
}

func (s *Server) handleGetMonitor(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	d, err := s.loadMonitorDetail(r, c, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

func (s *Server) handleCreateMonitor(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in service.MonitorInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	id, err := s.Monitors.Create(r.Context(), c.actor(), in)
	if err != nil {
		return err
	}
	d, err := s.loadMonitorDetail(r, c, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, d)
	return nil
}

func (s *Server) handleUpdateMonitor(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.MonitorInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Monitors.Update(r.Context(), c.actor(), id, in); err != nil {
		return err
	}
	d, err := s.loadMonitorDetail(r, c, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

func (s *Server) handleDeleteMonitor(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Monitors.Delete(r.Context(), c.actor(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type bulkRequest struct {
	IDs    []string `json:"ids"`
	Action string   `json:"action"`
}

func (s *Server) handleBulkMonitors(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in bulkRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	for _, id := range in.IDs {
		if !uuidRe.MatchString(id) {
			return bad("ids must be monitor ids.")
		}
	}
	var enabled bool
	switch in.Action {
	case "pause":
	case "resume":
		enabled = true
	default:
		return bad("action must be pause or resume.")
	}
	n, err := s.Monitors.SetEnabled(r.Context(), c.actor(), in.IDs, enabled)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]int{"updated": n})
	return nil
}

func (s *Server) handleRunNow(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Limiter.Allow(r.Context(), "run-now", id, 1, 10*time.Second); err != nil {
		return err
	}
	run, err := s.Monitors.RunNow(r.Context(), c.actor(), id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, run)
	return nil
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "run")
	if err != nil {
		return err
	}
	run, res, err := s.Store.Run(r.Context(), c.ws.ID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "result": res})
	return nil
}

func (s *Server) handleListChecks(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if _, err := s.Store.Monitor(r.Context(), c.ws.ID, id); err != nil {
		return err
	}
	outcome, err := oneOf(r, "outcome", "up", "degraded", "down")
	if err != nil {
		return err
	}
	trigger, err := oneOf(r, "trigger", "schedule", "manual", "seed")
	if err != nil {
		return err
	}
	region := r.URL.Query().Get("region")
	if len(region) > 16 {
		return bad("region is invalid.")
	}
	before, err := timeParam(r, "before")
	if err != nil {
		return err
	}
	from, err := timeParam(r, "from")
	if err != nil {
		return err
	}
	to, err := timeParam(r, "to")
	if err != nil {
		return err
	}
	limit, err := intParam(r, "limit", 50, 1, 200)
	if err != nil {
		return err
	}
	checks, err := s.Store.Checks(r.Context(), c.ws.ID, id, store.CheckFilter{Outcome: outcome, Region: region, Trigger: trigger,
		Before: before, From: from, To: to, Limit: limit})
	if err != nil {
		return err
	}
	if checks == nil {
		checks = []model.CheckResult{}
	}
	var next *time.Time
	if len(checks) == limit {
		t := checks[len(checks)-1].CheckedAt
		next = &t
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": checks, "next_before": next})
	return nil
}

type statsResponse struct {
	Window        store.Window         `json:"window"`
	Summary       store.Summary        `json:"summary"`
	Series        []store.SeriesPoint  `json:"series"`
	Incidents     []store.IncidentBand `json:"incidents"`
	Regions       []store.RegionStat   `json:"regions"`
	ExpectedCheck int                  `json:"expected_checks"`
	Previous      store.Summary        `json:"previous"`
	NoDataReason  *string              `json:"no_data_reason"`
}

func (s *Server) window(r *http.Request) (store.Window, error) {
	name := r.URL.Query().Get("window")
	if name == "" {
		name = "24h"
	}
	win, ok := store.ResolveWindow(name, time.Now())
	if !ok {
		return win, bad("window must be 1h, 24h or 7d.")
	}
	return win, nil
}

// handleMonitorStats returns current-window aggregates plus the previous
// window of equal length for comparison, and explains an empty window.
func (s *Server) handleMonitorStats(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	m, err := s.Store.Monitor(r.Context(), c.ws.ID, id)
	if err != nil {
		return err
	}
	win, err := s.window(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	out := statsResponse{Window: win}
	if out.Summary, err = s.Store.WindowSummary(ctx, c.ws.ID, id, win); err != nil {
		return err
	}
	if out.Series, err = s.Store.Series(ctx, c.ws.ID, id, win); err != nil {
		return err
	}
	if out.Incidents, err = s.Store.IncidentBands(ctx, c.ws.ID, id, win); err != nil {
		return err
	}
	if out.Regions, err = s.Store.RegionBreakdown(ctx, c.ws.ID, id, win); err != nil {
		return err
	}
	if out.ExpectedCheck, err = s.Store.ExpectedChecks(ctx, c.ws.ID, id, win); err != nil {
		return err
	}
	prev := win
	prev.From, prev.To = win.From.Add(-win.Duration), win.From
	if out.Previous, err = s.Store.WindowSummary(ctx, c.ws.ID, id, prev); err != nil {
		return err
	}
	if out.Incidents == nil {
		out.Incidents = []store.IncidentBand{}
	}
	if out.Regions == nil {
		out.Regions = []store.RegionStat{}
	}
	if out.Summary.Checks == 0 {
		reason := "No scheduled checks completed in this window."
		switch {
		case !m.Enabled:
			reason = "This monitor is paused, so no checks ran. Paused time is excluded from availability."
		case m.CreatedAt.After(win.From):
			reason = "This monitor was created during this window; checks appear after the first scheduled run."
		}
		out.NoDataReason = &reason
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type validateTargetRequest struct {
	URL string `json:"url"`
}

// handleValidateTarget runs the same SSRF checks as monitor creation without
// creating anything, so the form can explain problems inline.
func (s *Server) handleValidateTarget(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in validateTargetRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Limiter.Allow(r.Context(), "validate-target", c.user.ID, 30, time.Minute); err != nil {
		return err
	}
	u, err := s.Monitors.Policy.ValidateURL(strings.TrimSpace(in.URL))
	if err == nil {
		err = s.Monitors.Policy.CheckResolved(r.Context(), u)
	}
	resp := map[string]any{"ok": err == nil}
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), "invalid monitor URL: ")
		if errors.Is(err, netguard.ErrBlockedDestination) {
			msg = "This address resolves to a private, loopback, link-local or metadata network and cannot be monitored."
		}
		resp["message"] = msg
	} else if s.Monitors.Policy.Allowlisted(u.Host) {
		resp["note"] = "Allowed by the development target allowlist (not available in production)."
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

func (s *Server) handleServices(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	svcs, err := s.Store.Services(r.Context(), c.ws.ID)
	if err != nil {
		return err
	}
	if svcs == nil {
		svcs = []model.Service{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": svcs})
	return nil
}
