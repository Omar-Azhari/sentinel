package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/domain"
	"sentinel/internal/model"
	"sentinel/internal/platform/db"
)

func (s *Store) StatusPages(ctx context.Context, wsID string) ([]model.StatusPage, error) {
	rows, err := s.Pool.Query(ctx, statusPageSelect+` WHERE workspace_id = $1 ORDER BY created_at`, wsID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.StatusPage, error) { return scanStatusPage(r) })
}

const statusPageSelect = `SELECT id, workspace_id, slug, title, intro, published_title, published_intro, published_at, published_by,
	draft_updated_at, (published_at IS NULL OR draft_updated_at > published_at) FROM status_pages`

func scanStatusPage(r pgx.Row) (model.StatusPage, error) {
	var p model.StatusPage
	err := r.Scan(&p.ID, &p.WorkspaceID, &p.Slug, &p.Title, &p.Intro, &p.PublishedTitle, &p.PublishedIntro, &p.PublishedAt,
		&p.PublishedBy, &p.DraftUpdatedAt, &p.HasUnpublished)
	return p, err
}

func (s *Store) StatusPage(ctx context.Context, q db.Querier, wsID, id string) (model.StatusPage, error) {
	if q == nil {
		q = s.Pool
	}
	p, err := scanStatusPage(q.QueryRow(ctx, statusPageSelect+` WHERE workspace_id = $1 AND id = $2`, wsID, id))
	return p, notFound(err)
}

// StatusComponents returns one row per workspace service, merged with any
// existing component configuration for the page.
func (s *Store) StatusComponents(ctx context.Context, wsID, pageID string) ([]model.PublicComponent, error) {
	rows, err := s.Pool.Query(ctx, `SELECT COALESCE(pc.id::text, ''), sv.id, sv.name, COALESCE(pc.display_name, sv.name), COALESCE(pc.description, ''),
			COALESCE(pc.position, sv.position), COALESCE(pc.draft_included, false), COALESCE(pc.published, false),
			pc.published_display_name, pc.published_description, pc.published_position
		FROM services sv LEFT JOIN public_components pc ON pc.service_id = sv.id AND pc.status_page_id = $2
		WHERE sv.workspace_id = $1 ORDER BY COALESCE(pc.position, sv.position), sv.name`, wsID, pageID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.PublicComponent, error) {
		var c model.PublicComponent
		err := r.Scan(&c.ID, &c.ServiceID, &c.ServiceName, &c.DisplayName, &c.Description, &c.Position, &c.DraftIncluded, &c.Published,
			&c.PublishedDisplayName, &c.PublishedDescription, &c.PublishedPosition)
		return c, err
	})
}

func (s *Store) StatusIncidents(ctx context.Context, wsID, pageID string, publishedOnly bool, since time.Time) ([]model.StatusIncident, error) {
	q := `SELECT id, status_page_id, incident_id, title, impact, component_ids, current_status, created_at, first_published_at, resolved_at
		FROM status_incidents WHERE workspace_id = $1 AND status_page_id = $2 AND (resolved_at IS NULL OR resolved_at >= $3)`
	if publishedOnly {
		q += ` AND first_published_at IS NOT NULL`
	}
	q += ` ORDER BY COALESCE(first_published_at, created_at) DESC LIMIT 50`
	rows, err := s.Pool.Query(ctx, q, wsID, pageID, since)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.StatusIncident, error) {
		var si model.StatusIncident
		err := r.Scan(&si.ID, &si.StatusPageID, &si.IncidentID, &si.Title, &si.Impact, &si.ComponentIDs, &si.CurrentStatus,
			&si.CreatedAt, &si.FirstPublishedAt, &si.ResolvedAt)
		return si, err
	})
	if err != nil || len(list) == 0 {
		return list, err
	}
	ids := make([]string, len(list))
	pos := map[string]int{}
	for i, si := range list {
		ids[i] = si.ID
		pos[si.ID] = i
		list[i].Updates = []model.StatusUpdate{}
	}
	uq := `SELECT id, status_incident_id, status, body, state, created_by, created_at, published_at, published_by
		FROM status_updates WHERE status_incident_id = ANY($1::uuid[])`
	if publishedOnly {
		uq += ` AND state = 'published'`
	}
	uq += ` ORDER BY COALESCE(published_at, created_at) DESC`
	urows, err := s.Pool.Query(ctx, uq, ids)
	if err != nil {
		return nil, err
	}
	defer urows.Close()
	for urows.Next() {
		var u model.StatusUpdate
		if err := urows.Scan(&u.ID, &u.StatusIncidentID, &u.Status, &u.Body, &u.State, &u.CreatedBy, &u.CreatedAt, &u.PublishedAt, &u.PublishedBy); err != nil {
			return nil, err
		}
		list[pos[u.StatusIncidentID]].Updates = append(list[pos[u.StatusIncidentID]].Updates, u)
	}
	return list, urows.Err()
}

// Public payload --------------------------------------------------------------
//
// These types are the complete public contract. They deliberately contain no
// monitor names, target URLs, error details, internal incident IDs, notes,
// owners or check counts. TestPublicPayloadFiltering guards this.

type PublicPage struct {
	Slug            string            `json:"slug"`
	Title           string            `json:"title"`
	Intro           string            `json:"intro"`
	Timezone        string            `json:"timezone"`
	Overall         string            `json:"overall"`
	PublishedAt     *time.Time        `json:"published_at"`
	GeneratedAt     time.Time         `json:"generated_at"`
	Components      []PublicComponent `json:"components"`
	ActiveIncidents []PublicIncident  `json:"active_incidents"`
	PastIncidents   []PublicIncident  `json:"past_incidents"`
	Preview         bool              `json:"preview,omitempty"`
}

type PublicComponent struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Status      string      `json:"status"`
	Days        []PublicDay `json:"days"`
}

type PublicDay struct {
	Date         string   `json:"date"`
	Availability *float64 `json:"availability"`
	HasIncident  bool     `json:"has_incident"`
}

type PublicIncident struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	Impact     string         `json:"impact"`
	Status     string         `json:"status"`
	Components []string       `json:"components"`
	StartedAt  *time.Time     `json:"started_at"`
	ResolvedAt *time.Time     `json:"resolved_at"`
	Updates    []PublicUpdate `json:"updates"`
}

type PublicUpdate struct {
	Status      string     `json:"status"`
	Body        string     `json:"body"`
	PublishedAt *time.Time `json:"published_at"`
	Draft       bool       `json:"draft,omitempty"`
}

type pageRow struct {
	id, wsID, slug, title, intro, tz string
	publishedAt                      *time.Time
}

// PublicPage builds the public payload. With preview=true it uses draft
// configuration and includes draft updates (marked), for the editor only.
func (s *Store) PublicPage(ctx context.Context, slug string, preview bool, wsID string, days int) (PublicPage, error) {
	var p pageRow
	var pubTitle, pubIntro *string
	err := s.Pool.QueryRow(ctx, `SELECT sp.id, sp.workspace_id, sp.slug, sp.title, sp.intro, sp.published_title, sp.published_intro,
			sp.published_at, w.display_timezone
		FROM status_pages sp JOIN workspaces w ON w.id = sp.workspace_id
		WHERE sp.slug = $1 AND ($2 = '' OR sp.workspace_id = NULLIF($2, '')::uuid)`, slug, wsID).
		Scan(&p.id, &p.wsID, &p.slug, &p.title, &p.intro, &pubTitle, &pubIntro, &p.publishedAt, &p.tz)
	if err != nil {
		return PublicPage{}, notFound(err)
	}
	if !preview {
		if p.publishedAt == nil || pubTitle == nil {
			return PublicPage{}, ErrNotFound
		}
		p.title, p.intro = *pubTitle, deref(pubIntro)
	}
	out := PublicPage{Slug: p.slug, Title: p.title, Intro: p.intro, Timezone: p.tz, PublishedAt: p.publishedAt,
		GeneratedAt: time.Now().UTC(), Preview: preview, Components: []PublicComponent{},
		ActiveIncidents: []PublicIncident{}, PastIncidents: []PublicIncident{}}

	compQ := `SELECT pc.id, pc.service_id, pc.published_display_name, COALESCE(pc.published_description, '') FROM public_components pc
		WHERE pc.status_page_id = $1 AND pc.published ORDER BY pc.published_position, pc.published_display_name`
	if preview {
		compQ = `SELECT pc.id, pc.service_id, pc.display_name, pc.description FROM public_components pc
			WHERE pc.status_page_id = $1 AND pc.draft_included ORDER BY pc.position, pc.display_name`
	}
	rows, err := s.Pool.Query(ctx, compQ, p.id)
	if err != nil {
		return out, err
	}
	type comp struct{ id, serviceID, name, desc string }
	var comps []comp
	for rows.Next() {
		var c comp
		if err := rows.Scan(&c.id, &c.serviceID, &c.name, &c.desc); err != nil {
			rows.Close()
			return out, err
		}
		comps = append(comps, c)
	}
	rows.Close()
	names := map[string]string{}
	var serviceIDs []string
	for _, c := range comps {
		names[c.id] = c.name
		serviceIDs = append(serviceIDs, c.serviceID)
	}

	// Live status per service from enabled monitors' confirmed state.
	statuses := map[string][]domain.Status{}
	if len(serviceIDs) > 0 {
		srows, err := s.Pool.Query(ctx, `SELECT m.service_id, COALESCE(st.status, 'unknown') FROM monitors m
			LEFT JOIN monitor_state st ON st.monitor_id = m.id
			WHERE m.service_id = ANY($1::uuid[]) AND m.enabled AND m.deleted_at IS NULL`, serviceIDs)
		if err != nil {
			return out, err
		}
		for srows.Next() {
			var sid, st string
			if err := srows.Scan(&sid, &st); err != nil {
				srows.Close()
				return out, err
			}
			statuses[sid] = append(statuses[sid], domain.Status(st))
		}
		srows.Close()
	}
	daily, err := s.dailyAvailability(ctx, p.wsID, serviceIDs, p.tz, days)
	if err != nil {
		return out, err
	}

	incidents, err := s.StatusIncidents(ctx, p.wsID, p.id, !preview, time.Now().Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		return out, err
	}
	incidentDays := map[string]map[string]bool{} // component id -> local date -> true
	loc, lerr := time.LoadLocation(p.tz)
	if lerr != nil {
		loc = time.UTC
	}
	for _, si := range incidents {
		pi := PublicIncident{ID: si.ID, Title: si.Title, Impact: si.Impact, Status: si.CurrentStatus, StartedAt: si.FirstPublishedAt,
			ResolvedAt: si.ResolvedAt, Components: []string{}, Updates: []PublicUpdate{}}
		for _, cid := range si.ComponentIDs {
			if n, ok := names[cid]; ok {
				pi.Components = append(pi.Components, n)
			}
		}
		for _, u := range si.Updates {
			pu := PublicUpdate{Status: u.Status, Body: u.Body, PublishedAt: u.PublishedAt}
			if u.State == "draft" {
				pu.Draft = true
			}
			pi.Updates = append(pi.Updates, pu)
		}
		if len(pi.Updates) == 0 {
			continue
		}
		start := si.CreatedAt
		if si.FirstPublishedAt != nil {
			start = *si.FirstPublishedAt
		}
		end := time.Now()
		if si.ResolvedAt != nil {
			end = *si.ResolvedAt
		}
		for _, cid := range si.ComponentIDs {
			if incidentDays[cid] == nil {
				incidentDays[cid] = map[string]bool{}
			}
			for d := start.In(loc); !d.After(end.In(loc)); d = d.AddDate(0, 0, 1) {
				incidentDays[cid][d.Format("2006-01-02")] = true
			}
			incidentDays[cid][end.In(loc).Format("2006-01-02")] = true
		}
		if si.ResolvedAt == nil {
			out.ActiveIncidents = append(out.ActiveIncidents, pi)
		} else {
			out.PastIncidents = append(out.PastIncidents, pi)
		}
	}

	worst := 0
	rank := map[string]int{"no_data": 0, "operational": 0, "degraded_performance": 1, "partial_outage": 2, "major_outage": 3}
	allNoData := len(comps) > 0
	today := time.Now().In(loc)
	for _, c := range comps {
		st := domain.PublicComponentStatus(statuses[c.serviceID])
		if st != "no_data" {
			allNoData = false
		}
		if rank[st] > worst {
			worst = rank[st]
		}
		pc := PublicComponent{ID: c.id, Name: c.name, Description: c.desc, Status: st}
		for i := days - 1; i >= 0; i-- {
			date := today.AddDate(0, 0, -i).Format("2006-01-02")
			day := PublicDay{Date: date, HasIncident: incidentDays[c.id][date]}
			if v, ok := daily[c.serviceID][date]; ok {
				vv := v
				day.Availability = &vv
			}
			pc.Days = append(pc.Days, day)
		}
		out.Components = append(out.Components, pc)
	}
	out.Overall = map[int]string{0: "operational", 1: "degraded_performance", 2: "partial_outage", 3: "major_outage"}[worst]
	if allNoData {
		out.Overall = "no_data"
	}
	return out, nil
}

// dailyAvailability returns service -> local date -> availability % using raw
// results and hourly rollups (no double counting: rollups only for hours
// older than the earliest raw hour present).
func (s *Store) dailyAvailability(ctx context.Context, wsID string, serviceIDs []string, tz string, days int) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{}
	if len(serviceIDs) == 0 {
		return out, nil
	}
	from := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	rows, err := s.Pool.Query(ctx, `WITH raw_start AS (
			SELECT COALESCE(date_trunc('hour', min(checked_at)), now()) AS t FROM check_results WHERE workspace_id = $1
		)
		SELECT service_id, d, sum(good)::float8 / NULLIF(sum(total), 0)::float8 * 100 FROM (
			SELECT m.service_id, to_char(c.checked_at AT TIME ZONE $3, 'YYYY-MM-DD') AS d,
				count(*) FILTER (WHERE c.outcome <> 'down') AS good, count(*) AS total
			FROM check_results c JOIN monitors m ON m.id = c.monitor_id, raw_start
			WHERE c.workspace_id = $1 AND m.service_id = ANY($2::uuid[]) AND c.trigger IN ('schedule', 'seed')
			  AND c.checked_at >= $4 AND c.checked_at >= raw_start.t
			GROUP BY 1, 2
			UNION ALL
			SELECT m.service_id, to_char(r.bucket_start AT TIME ZONE $3, 'YYYY-MM-DD'), sum(r.up + r.degraded), sum(r.total)
			FROM check_rollups_hourly r JOIN monitors m ON m.id = r.monitor_id, raw_start
			WHERE r.workspace_id = $1 AND m.service_id = ANY($2::uuid[]) AND r.bucket_start >= $4 AND r.bucket_start < raw_start.t
			GROUP BY 1, 2
		) x GROUP BY 1, 2`, wsID, serviceIDs, tz, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, d string
		var v *float64
		if err := rows.Scan(&sid, &d, &v); err != nil {
			return nil, err
		}
		if v == nil {
			continue
		}
		if out[sid] == nil {
			out[sid] = map[string]float64{}
		}
		out[sid][d] = *v
	}
	return out, rows.Err()
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
