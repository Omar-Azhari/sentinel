package api

import (
	"net/http"
	"time"

	"sentinel/internal/model"
	"sentinel/internal/store"
	"sentinel/internal/summary"
)

func (s *Server) handleListIncidents(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	q := r.URL.Query()
	status, err := oneOf(r, "status", "active", "resolved", "all")
	if err != nil {
		return err
	}
	sev, err := oneOf(r, "severity", "sev1", "sev2", "sev3")
	if err != nil {
		return err
	}
	svc, err := optionalUUID(q.Get("service"))
	if err != nil {
		return err
	}
	mon, err := optionalUUID(q.Get("monitor"))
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
	items, total, err := s.Store.ListIncidents(r.Context(), c.ws.ID, store.IncidentFilter{Status: status, Severity: sev, ServiceID: svc,
		MonitorID: mon, Page: pg, PageSize: size})
	if err != nil {
		return err
	}
	if items == nil {
		items = []model.Incident{}
	}
	writeJSON(w, http.StatusOK, page[model.Incident]{Items: items, Total: total, Page: pg, PageSize: size})
	return nil
}

type incidentDetail struct {
	Incident      model.Incident        `json:"incident"`
	Events        []model.IncidentEvent `json:"events"`
	Checks        []model.CheckResult   `json:"checks"`
	Notifications []model.Notification  `json:"notifications"`
	Monitor       *monitorDetail        `json:"monitor"`
}

func (s *Server) handleGetIncident(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	inc, err := s.Store.Incident(ctx, nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	out := incidentDetail{Incident: inc}
	if out.Events, err = s.Store.IncidentEvents(ctx, c.ws.ID, id); err != nil {
		return err
	}
	if out.Checks, err = s.Store.IncidentChecks(ctx, c.ws.ID, inc, 60); err != nil {
		return err
	}
	if out.Notifications, err = s.Store.Notifications(ctx, c.ws.ID, store.NotificationFilter{IncidentID: id, Limit: 50}); err != nil {
		return err
	}
	if inc.MonitorID != nil {
		if d, err := s.loadMonitorDetail(r, c, *inc.MonitorID); err == nil {
			out.Monitor = &d
		}
	}
	if out.Events == nil {
		out.Events = []model.IncidentEvent{}
	}
	if out.Checks == nil {
		out.Checks = []model.CheckResult{}
	}
	if out.Notifications == nil {
		out.Notifications = []model.Notification{}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) incidentAction(w http.ResponseWriter, r *http.Request, c *reqCtx, fn func(id string) (any, error)) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	extra, err := fn(id)
	if err != nil {
		return err
	}
	inc, err := s.Store.Incident(r.Context(), nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"incident": inc, "result": extra})
	return nil
}

func (s *Server) handleAcknowledge(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	return s.incidentAction(w, r, c, func(id string) (any, error) { return nil, s.Incidents.Acknowledge(r.Context(), c.actor(), id) })
}

type assignRequest struct {
	UserID *string `json:"user_id"`
}

func (s *Server) handleAssign(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in assignRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if in.UserID != nil && *in.UserID != "" && !uuidRe.MatchString(*in.UserID) {
		return bad("user_id must be a user id or null.")
	}
	return s.incidentAction(w, r, c, func(id string) (any, error) { return nil, s.Incidents.Assign(r.Context(), c.actor(), id, in.UserID) })
}

type noteRequest struct {
	Body string `json:"body"`
}

func (s *Server) handleNote(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in noteRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	return s.incidentAction(w, r, c, func(id string) (any, error) { return nil, s.Incidents.AddNote(r.Context(), c.actor(), id, in.Body) })
}

type severityRequest struct {
	Severity string `json:"severity"`
}

func (s *Server) handleSeverity(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in severityRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	return s.incidentAction(w, r, c, func(id string) (any, error) {
		return nil, s.Incidents.SetSeverity(r.Context(), c.actor(), id, in.Severity)
	})
}

type resolveRequest struct {
	Note string `json:"note"`
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	var in resolveRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	return s.incidentAction(w, r, c, func(id string) (any, error) { return s.Incidents.Resolve(r.Context(), c.actor(), id, in.Note) })
}

// handleIncidentSummary builds the deterministic evidence summary on demand.
func (s *Server) handleIncidentSummary(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	inc, err := s.Store.Incident(ctx, nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	in := summary.Input{Incident: inc, Now: time.Now()}
	if in.Events, err = s.Store.IncidentEvents(ctx, c.ws.ID, id); err != nil {
		return err
	}
	if in.Checks, in.WindowChecks, in.WindowFailed, err = s.Store.SummaryChecks(ctx, c.ws.ID, inc); err != nil {
		return err
	}
	related, err := s.Store.RelatedIncidents(ctx, c.ws.ID, inc)
	if err != nil {
		return err
	}
	for _, x := range related {
		in.Related = append(in.Related, summary.RelatedIncident{ID: x.ID, Number: x.Number, Title: x.Title, ServiceName: x.ServiceName, OpenedAt: x.OpenedAt})
	}
	if inc.MonitorID != nil {
		if in.Changes, err = s.Store.MonitorChangesBefore(ctx, c.ws.ID, *inc.MonitorID, inc.OpenedAt); err != nil {
			return err
		}
		if m, err := s.Store.Monitor(ctx, c.ws.ID, *inc.MonitorID); err == nil {
			in.Regions = m.Regions
		}
	}
	writeJSON(w, http.StatusOK, summary.Build(in))
	return nil
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	status, err := oneOf(r, "status", "pending", "sent", "failed", "suppressed", "dead")
	if err != nil {
		return err
	}
	inc, err := optionalUUID(r.URL.Query().Get("incident"))
	if err != nil {
		return err
	}
	limit, err := intParam(r, "limit", 50, 1, 200)
	if err != nil {
		return err
	}
	items, err := s.Store.Notifications(r.Context(), c.ws.ID, store.NotificationFilter{Status: status, IncidentID: inc, Limit: limit})
	if err != nil {
		return err
	}
	if items == nil {
		items = []model.Notification{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}
