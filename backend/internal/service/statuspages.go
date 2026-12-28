package service

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/events"
	"sentinel/internal/model"
	"sentinel/internal/platform/db"
)

type StatusPageService struct{ *Deps }

type ComponentDraft struct {
	ServiceID   string `json:"service_id"`
	Included    bool   `json:"included"`
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
	Position    int    `json:"position"`
}

type StatusPageDraft struct {
	Title      *string          `json:"title"`
	Intro      *string          `json:"intro"`
	Components []ComponentDraft `json:"components"`
}

// UpdateDraft changes only draft fields; nothing becomes public until Publish.
func (s *StatusPageService) UpdateDraft(ctx context.Context, actor Actor, pageID string, in StatusPageDraft) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	ve := &ValidationError{}
	return s.tx(ctx, func(tx pgx.Tx) error {
		page, err := s.Store.StatusPage(ctx, tx, actor.WorkspaceID, pageID)
		if err != nil {
			return err
		}
		title, intro := page.Title, page.Intro
		if in.Title != nil {
			title = strings.TrimSpace(*in.Title)
		}
		if in.Intro != nil {
			intro = strings.TrimSpace(*in.Intro)
		}
		if title == "" || len(title) > 80 {
			ve.add("title", "Title is required (1–80 characters).")
		}
		if len(intro) > 500 {
			ve.add("intro", "Introduction must be at most 500 characters.")
		}
		for i, c := range in.Components {
			ok, err := s.Store.ServiceInWorkspace(ctx, tx, actor.WorkspaceID, c.ServiceID)
			if err != nil {
				return err
			}
			if !ok {
				ve.add(fmt.Sprintf("components[%d].service_id", i), "Service not found in this workspace.")
			}
			name := strings.TrimSpace(c.DisplayName)
			if name == "" || len(name) > 80 {
				ve.add(fmt.Sprintf("components[%d].display_name", i), "Public name is required (1–80 characters).")
			}
			if len(c.Description) > 200 {
				ve.add(fmt.Sprintf("components[%d].description", i), "Description must be at most 200 characters.")
			}
		}
		if err := ve.orNil(); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE status_pages SET title = $3, intro = $4, draft_updated_at = now() WHERE workspace_id = $1 AND id = $2`,
			actor.WorkspaceID, pageID, title, intro); err != nil {
			return err
		}
		for _, c := range in.Components {
			if _, err := tx.Exec(ctx, `INSERT INTO public_components (status_page_id, workspace_id, service_id, display_name, description, position, draft_included)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				ON CONFLICT (status_page_id, service_id) DO UPDATE SET display_name = EXCLUDED.display_name, description = EXCLUDED.description,
					position = EXCLUDED.position, draft_included = EXCLUDED.draft_included`,
				pageID, actor.WorkspaceID, c.ServiceID, strings.TrimSpace(c.DisplayName), strings.TrimSpace(c.Description), c.Position, c.Included); err != nil {
				return err
			}
		}
		return s.Store.Audit(ctx, tx, actor.audit("status_page.draft_update", "status_page", pageID, map[string]any{"components": len(in.Components)}))
	})
}

// Publish copies the draft configuration to the published columns. Owner
// only, and the caller must send confirm=true after reviewing the preview.
func (s *StatusPageService) Publish(ctx context.Context, actor Actor, pageID string, confirm bool) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	if !confirm {
		return &ValidationError{Fields: map[string]string{"confirm": "Publishing makes this page public. Send confirm=true after reviewing the preview."}}
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		page, err := s.Store.StatusPage(ctx, tx, actor.WorkspaceID, pageID)
		if err != nil {
			return err
		}
		var included int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM public_components WHERE status_page_id = $1 AND draft_included`, pageID).Scan(&included); err != nil {
			return err
		}
		if included == 0 {
			return &ValidationError{Fields: map[string]string{"components": "Select at least one component before publishing."}}
		}
		if _, err := tx.Exec(ctx, `UPDATE status_pages SET published_title = title, published_intro = intro, published_at = now(),
			published_by = $2 WHERE id = $1`, pageID, actor.UserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE public_components SET published = draft_included, published_display_name = display_name,
			published_description = description, published_position = position WHERE status_page_id = $1`, pageID); err != nil {
			return err
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "status_page.published", Severity: "info", SubjectType: "status_page",
			SubjectID: pageID, Summary: fmt.Sprintf("%s published status page /status/%s (%d components)", actor.Name, page.Slug, included)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("status_page.publish", "status_page", pageID, map[string]any{"components": included}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

type StatusIncidentInput struct {
	Title        string   `json:"title"`
	Impact       string   `json:"impact"`
	ComponentIDs []string `json:"component_ids"`
	IncidentID   *string  `json:"incident_id"`
	Status       string   `json:"status"`
	Body         string   `json:"body"`
}

var publicStatuses = []string{"investigating", "identified", "monitoring", "resolved"}

// checkPublicText rejects public copy that mentions a monitored endpoint's
// host. Pasting an internal hostname into an update is an easy mistake to make.
func (s *StatusPageService) checkPublicText(ctx context.Context, q db.Querier, wsID, field, text string, ve *ValidationError) {
	rows, err := q.Query(ctx, `SELECT DISTINCT target_url FROM monitors WHERE workspace_id = $1 AND deleted_at IS NULL`, wsID)
	if err != nil {
		return
	}
	defer rows.Close()
	lower := strings.ToLower(text)
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(u.Host)) || strings.Contains(lower, strings.ToLower(raw)) {
			ve.add(field, fmt.Sprintf("Public text mentions the monitored endpoint %q. Remove internal hostnames and URLs before publishing.", u.Host))
			return
		}
	}
}

func (s *StatusPageService) CreateIncident(ctx context.Context, actor Actor, pageID string, in StatusIncidentInput) (string, error) {
	if err := actor.require(model.RoleEngineer); err != nil {
		return "", err
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Body = strings.TrimSpace(in.Body)
	ve := &ValidationError{}
	if in.Title == "" || len(in.Title) > 120 {
		ve.add("title", "Public title is required (1–120 characters).")
	}
	if !slices.Contains([]string{"none", "minor", "major", "critical"}, in.Impact) {
		ve.add("impact", "Impact must be none, minor, major or critical.")
	}
	if in.Status == "" {
		in.Status = "investigating"
	}
	if !slices.Contains(publicStatuses, in.Status) {
		ve.add("status", "Status must be investigating, identified, monitoring or resolved.")
	}
	if in.Body == "" || len(in.Body) > 2000 {
		ve.add("body", "First update is required (1–2000 characters).")
	}
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := s.Store.StatusPage(ctx, tx, actor.WorkspaceID, pageID); err != nil {
			return err
		}
		for _, cid := range in.ComponentIDs {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public_components WHERE id = $1 AND status_page_id = $2)`, cid, pageID).Scan(&ok); err != nil || !ok {
				ve.add("component_ids", "Affected components must belong to this status page.")
				break
			}
		}
		if in.IncidentID != nil && *in.IncidentID != "" {
			if _, err := s.Store.Incident(ctx, tx, actor.WorkspaceID, *in.IncidentID); err != nil {
				ve.add("incident_id", "Linked incident not found in this workspace.")
			}
		} else {
			in.IncidentID = nil
		}
		s.checkPublicText(ctx, tx, actor.WorkspaceID, "title", in.Title, ve)
		s.checkPublicText(ctx, tx, actor.WorkspaceID, "body", in.Body, ve)
		if err := ve.orNil(); err != nil {
			return err
		}
		if in.ComponentIDs == nil {
			in.ComponentIDs = []string{}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO status_incidents (status_page_id, workspace_id, incident_id, title, impact, component_ids, current_status, created_by)
			VALUES ($1, $2, $3, $4, $5, $6::uuid[], $7, $8) RETURNING id`, pageID, actor.WorkspaceID, in.IncidentID, in.Title, in.Impact,
			in.ComponentIDs, in.Status, actor.UserID).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO status_updates (status_incident_id, workspace_id, status, body, created_by) VALUES ($1, $2, $3, $4, $5)`,
			id, actor.WorkspaceID, in.Status, in.Body, actor.UserID); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("status_incident.create_draft", "status_incident", id, map[string]any{"title": in.Title}))
	})
	return id, err
}

func (s *StatusPageService) AddUpdate(ctx context.Context, actor Actor, statusIncidentID, status, body string) (string, error) {
	if err := actor.require(model.RoleEngineer); err != nil {
		return "", err
	}
	body = strings.TrimSpace(body)
	ve := &ValidationError{}
	if !slices.Contains(publicStatuses, status) {
		ve.add("status", "Status must be investigating, identified, monitoring or resolved.")
	}
	if body == "" || len(body) > 2000 {
		ve.add("body", "Update text is required (1–2000 characters).")
	}
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM status_incidents WHERE workspace_id = $1 AND id = $2)`,
			actor.WorkspaceID, statusIncidentID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		s.checkPublicText(ctx, tx, actor.WorkspaceID, "body", body, ve)
		if err := ve.orNil(); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO status_updates (status_incident_id, workspace_id, status, body, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			statusIncidentID, actor.WorkspaceID, status, body, actor.UserID).Scan(&id)
	})
	return id, err
}

// PublishUpdate makes one drafted update public. Engineers may publish
// incident communications; changing which components exist is owner-only.
func (s *StatusPageService) PublishUpdate(ctx context.Context, actor Actor, updateID string, confirm bool) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	if !confirm {
		return &ValidationError{Fields: map[string]string{"confirm": "Publishing makes this update public. Send confirm=true after reviewing the preview."}}
	}
	var ev *events.Event
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var siID, status, body, state, title string
		var incidentID *string
		err := tx.QueryRow(ctx, `SELECT u.status_incident_id, u.status, u.body, u.state, si.title, si.incident_id
			FROM status_updates u JOIN status_incidents si ON si.id = u.status_incident_id
			WHERE u.workspace_id = $1 AND u.id = $2 FOR UPDATE OF u, si`, actor.WorkspaceID, updateID).
			Scan(&siID, &status, &body, &state, &title, &incidentID)
		if db.IsNoRows(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state == "published" {
			return conflict("This update is already published.")
		}
		ve := &ValidationError{}
		s.checkPublicText(ctx, tx, actor.WorkspaceID, "body", body, ve)
		s.checkPublicText(ctx, tx, actor.WorkspaceID, "title", title, ve)
		if err := ve.orNil(); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE status_updates SET state = 'published', published_at = now(), published_by = $2 WHERE id = $1`,
			updateID, actor.UserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE status_incidents SET current_status = $2, first_published_at = COALESCE(first_published_at, now()),
			resolved_at = CASE WHEN $2 = 'resolved' THEN now() ELSE NULL END WHERE id = $1`, siID, status); err != nil {
			return err
		}
		if incidentID != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, actor_user_id, type, visibility, body, data)
				VALUES ($1, $2, 'user', $3, 'status_update_published', 'public', $4, $5)`, *incidentID, actor.WorkspaceID, actor.UserID, body,
				mustJSONb(map[string]any{"status": status, "status_incident_id": siID})); err != nil {
				return err
			}
		}
		ev = &events.Event{WorkspaceID: actor.WorkspaceID, Kind: "status_update.published", Severity: "info", SubjectType: "status_incident",
			SubjectID: siID, Summary: fmt.Sprintf("%s published a public update (%s): %s", actor.Name, status, title)}
		if err := recordEvents(ctx, tx, ev); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("status_update.publish", "status_update", updateID, map[string]any{"status": status}))
	})
	if err == nil && ev != nil {
		publish(ctx, s.Pub, ev)
	}
	return err
}

// DeleteDraft removes an unpublished update (and an empty, never-published incident).
func (s *StatusPageService) DeleteDraft(ctx context.Context, actor Actor, updateID string) error {
	if err := actor.require(model.RoleEngineer); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var siID string
		err := tx.QueryRow(ctx, `DELETE FROM status_updates WHERE workspace_id = $1 AND id = $2 AND state = 'draft' RETURNING status_incident_id`,
			actor.WorkspaceID, updateID).Scan(&siID)
		if db.IsNoRows(err) {
			return conflict("Only draft updates can be deleted.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM status_incidents WHERE id = $1 AND first_published_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM status_updates WHERE status_incident_id = $1)`, siID); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("status_update.delete_draft", "status_update", updateID, nil))
	})
}
