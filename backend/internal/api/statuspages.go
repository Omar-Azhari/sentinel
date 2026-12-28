package api

import (
	"net/http"
	"regexp"
	"time"

	"sentinel/internal/model"
	"sentinel/internal/service"
	"sentinel/internal/store"
)

func (s *Server) handleListStatusPages(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	pages, err := s.Store.StatusPages(r.Context(), c.ws.ID)
	if err != nil {
		return err
	}
	if pages == nil {
		pages = []model.StatusPage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": pages})
	return nil
}

type statusPageDetail struct {
	Page       model.StatusPage        `json:"page"`
	Components []model.PublicComponent `json:"components"`
	Incidents  []model.StatusIncident  `json:"incidents"`
}

func (s *Server) handleGetStatusPage(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	p, err := s.Store.StatusPage(ctx, nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	out := statusPageDetail{Page: p}
	if out.Components, err = s.Store.StatusComponents(ctx, c.ws.ID, id); err != nil {
		return err
	}
	if out.Incidents, err = s.Store.StatusIncidents(ctx, c.ws.ID, id, false, time.Now().AddDate(0, 0, -30)); err != nil {
		return err
	}
	if out.Components == nil {
		out.Components = []model.PublicComponent{}
	}
	if out.Incidents == nil {
		out.Incidents = []model.StatusIncident{}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleUpdateStatusDraft(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.StatusPageDraft
	if err := decode(w, r, &in); err != nil {
		return err
	}
	for _, comp := range in.Components {
		if !uuidRe.MatchString(comp.ServiceID) {
			return bad("components[].service_id must be a service id.")
		}
	}
	if err := s.Status.UpdateDraft(r.Context(), c.actor(), id, in); err != nil {
		return err
	}
	return s.handleGetStatusPage(w, r, c)
}

// handlePreviewStatusPage renders exactly what the public payload would be
// after publishing the current draft, using the same filtering code.
func (s *Server) handlePreviewStatusPage(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	p, err := s.Store.StatusPage(r.Context(), nil, c.ws.ID, id)
	if err != nil {
		return err
	}
	pp, err := s.Store.PublicPage(r.Context(), p.Slug, true, c.ws.ID, 90)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, pp)
	return nil
}

type confirmRequest struct {
	Confirm bool `json:"confirm"`
}

func (s *Server) handlePublishStatusPage(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in confirmRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Status.Publish(r.Context(), c.actor(), id, in.Confirm); err != nil {
		return err
	}
	return s.handleGetStatusPage(w, r, c)
}

func (s *Server) handleCreateStatusIncident(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in service.StatusIncidentInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	for _, cid := range in.ComponentIDs {
		if !uuidRe.MatchString(cid) {
			return bad("component_ids must be component ids.")
		}
	}
	if in.IncidentID != nil && *in.IncidentID != "" && !uuidRe.MatchString(*in.IncidentID) {
		return bad("incident_id must be an incident id.")
	}
	sid, err := s.Status.CreateIncident(r.Context(), c.actor(), id, in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": sid})
	return nil
}

type statusUpdateRequest struct {
	Status string `json:"status"`
	Body   string `json:"body"`
}

func (s *Server) handleAddStatusUpdate(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "sid")
	if err != nil {
		return err
	}
	var in statusUpdateRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	uid, err := s.Status.AddUpdate(r.Context(), c.actor(), id, in.Status, in.Body)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": uid})
	return nil
}

func (s *Server) handlePublishStatusUpdate(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "uid")
	if err != nil {
		return err
	}
	var in confirmRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.Status.PublishUpdate(r.Context(), c.actor(), id, in.Confirm); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleDeleteStatusUpdate(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	id, err := pathID(r, "uid")
	if err != nil {
		return err
	}
	if err := s.Status.DeleteDraft(r.Context(), c.actor(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// handlePublicStatus is unauthenticated. It serves only published
// configuration and published updates; see store.PublicPage.
func (s *Server) handlePublicStatus(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	slug := r.PathValue("slug")
	if !slugRe.MatchString(slug) {
		return store.ErrNotFound
	}
	if err := s.Limiter.Allow(r.Context(), "public-status", c.ip, 120, time.Minute); err != nil {
		return err
	}
	p, err := s.Store.PublicPage(r.Context(), slug, false, "", 90)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "public, max-age=15")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, http.StatusOK, p)
	return nil
}
