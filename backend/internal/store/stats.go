package store

import (
	"context"
	"fmt"
	"time"

	"sentinel/internal/domain"
)

// Window describes a dashboard period and its bucket size.
type Window struct {
	Name          string        `json:"name"`
	Duration      time.Duration `json:"-"`
	Bucket        time.Duration `json:"-"`
	BucketSeconds int           `json:"bucket_seconds"`
	MatrixBucket  time.Duration `json:"-"`
	From          time.Time     `json:"from"`
	To            time.Time     `json:"to"`
}

// ResolveWindow aligns a named window to bucket boundaries in UTC.
func ResolveWindow(name string, now time.Time) (Window, bool) {
	specs := map[string][3]time.Duration{
		"1h":  {time.Hour, time.Minute, 5 * time.Minute},
		"24h": {24 * time.Hour, 15 * time.Minute, time.Hour},
		"7d":  {7 * 24 * time.Hour, 2 * time.Hour, 6 * time.Hour},
	}
	sp, ok := specs[name]
	if !ok {
		return Window{}, false
	}
	now = now.UTC()
	to := now.Truncate(sp[1]).Add(sp[1])
	from := to.Add(-sp[0])
	return Window{Name: name, Duration: sp[0], Bucket: sp[1], BucketSeconds: int(sp[1].Seconds()), MatrixBucket: sp[2], From: from, To: to}, true
}

func interval(d time.Duration) string { return fmt.Sprintf("%d seconds", int(d.Seconds())) }

type SeriesPoint struct {
	Start    time.Time `json:"start"`
	P50Ms    *float64  `json:"p50_ms"`
	P95Ms    *float64  `json:"p95_ms"`
	Checks   int       `json:"checks"`
	Good     int       `json:"good"`
	Degraded int       `json:"degraded"`
	Down     int       `json:"down"`
}

type Summary struct {
	Checks          int            `json:"checks"`
	SyntheticChecks int            `json:"synthetic_checks"`
	Up              int            `json:"up"`
	Degraded        int            `json:"degraded"`
	Down            int            `json:"down"`
	Availability    *float64       `json:"availability"` // percent; null = no data
	P50Ms           *float64       `json:"p50_ms"`
	P95Ms           *float64       `json:"p95_ms"`
	P99Ms           *float64       `json:"p99_ms"`
	LatencySamples  int            `json:"latency_samples"`
	LatestCheckAt   *time.Time     `json:"latest_check_at"`
	ErrorCategories map[string]int `json:"error_categories"`
}

// scope builds a WHERE fragment for workspace or single-monitor queries.
func scope(wsID, monitorID string) (string, []any) {
	if monitorID != "" {
		return "workspace_id = $1 AND monitor_id = $2", []any{wsID, monitorID}
	}
	return "workspace_id = $1", []any{wsID}
}

// WindowSummary computes exact aggregates over raw scheduled results.
// Percentiles use percentile_cont over checks that produced an HTTP response;
// timeouts and connection errors have no latency and are excluded from
// latency figures but counted as down for availability.
func (s *Store) WindowSummary(ctx context.Context, wsID, monitorID string, w Window) (Summary, error) {
	where, args := scope(wsID, monitorID)
	n := len(args)
	args = append(args, w.From, w.To)
	var sum Summary
	err := s.Pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*), count(*) FILTER (WHERE synthetic),
			count(*) FILTER (WHERE outcome = 'up'), count(*) FILTER (WHERE outcome = 'degraded'), count(*) FILTER (WHERE outcome = 'down'),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms), percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms),
			percentile_cont(0.99) WITHIN GROUP (ORDER BY latency_ms), count(latency_ms), max(checked_at)
		FROM check_results WHERE %s AND trigger IN ('schedule', 'seed') AND checked_at >= $%d AND checked_at < $%d`, where, n+1, n+2), args...).
		Scan(&sum.Checks, &sum.SyntheticChecks, &sum.Up, &sum.Degraded, &sum.Down, &sum.P50Ms, &sum.P95Ms, &sum.P99Ms, &sum.LatencySamples, &sum.LatestCheckAt)
	if err != nil {
		return sum, err
	}
	if a := domain.ComputeAvailability(sum.Up, sum.Degraded, sum.Down); a.HasData {
		v := a.Percent
		sum.Availability = &v
	}
	sum.ErrorCategories = map[string]int{}
	rows, err := s.Pool.Query(ctx, fmt.Sprintf(`SELECT error_category, count(*) FROM check_results
		WHERE %s AND trigger IN ('schedule', 'seed') AND checked_at >= $%d AND checked_at < $%d AND error_category IS NOT NULL
		GROUP BY 1`, where, n+1, n+2), args...)
	if err != nil {
		return sum, err
	}
	defer rows.Close()
	for rows.Next() {
		var cat string
		var c int
		if err := rows.Scan(&cat, &c); err != nil {
			return sum, err
		}
		sum.ErrorCategories[cat] = c
	}
	return sum, rows.Err()
}

// Series returns one point per bucket in the window (empty buckets included
// so charts can draw gaps as "no data").
func (s *Store) Series(ctx context.Context, wsID, monitorID string, w Window) ([]SeriesPoint, error) {
	where, args := scope(wsID, monitorID)
	n := len(args)
	args = append(args, interval(w.Bucket), w.From, w.To)
	rows, err := s.Pool.Query(ctx, fmt.Sprintf(`SELECT date_bin($%d::interval, checked_at, $%d) AS b,
			percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms), percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms),
			count(*)::int, count(*) FILTER (WHERE outcome <> 'down')::int, count(*) FILTER (WHERE outcome = 'degraded')::int,
			count(*) FILTER (WHERE outcome = 'down')::int
		FROM check_results WHERE %s AND trigger IN ('schedule', 'seed') AND checked_at >= $%d AND checked_at < $%d
		GROUP BY 1 ORDER BY 1`, n+1, n+2, where, n+2, n+3), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	got := map[time.Time]SeriesPoint{}
	for rows.Next() {
		var p SeriesPoint
		if err := rows.Scan(&p.Start, &p.P50Ms, &p.P95Ms, &p.Checks, &p.Good, &p.Degraded, &p.Down); err != nil {
			return nil, err
		}
		got[p.Start.UTC()] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []SeriesPoint
	for t := w.From; t.Before(w.To); t = t.Add(w.Bucket) {
		if p, ok := got[t]; ok {
			out = append(out, p)
		} else {
			out = append(out, SeriesPoint{Start: t})
		}
	}
	return out, nil
}

type IncidentBand struct {
	ID         string     `json:"id"`
	Number     int        `json:"number"`
	Title      string     `json:"title"`
	Severity   string     `json:"severity"`
	Status     string     `json:"status"`
	MonitorID  *string    `json:"monitor_id"`
	ServiceID  *string    `json:"service_id"`
	OpenedAt   time.Time  `json:"opened_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
}

func (s *Store) IncidentBands(ctx context.Context, wsID, monitorID string, w Window) ([]IncidentBand, error) {
	where, args := scope(wsID, monitorID)
	n := len(args)
	args = append(args, w.From, w.To)
	rows, err := s.Pool.Query(ctx, fmt.Sprintf(`SELECT id, number, title, severity, status, monitor_id, service_id, opened_at, resolved_at
		FROM incidents WHERE %s AND opened_at < $%d AND (resolved_at IS NULL OR resolved_at > $%d) ORDER BY opened_at`, where, n+2, n+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IncidentBand
	for rows.Next() {
		var b IncidentBand
		if err := rows.Scan(&b.ID, &b.Number, &b.Title, &b.Severity, &b.Status, &b.MonitorID, &b.ServiceID, &b.OpenedAt, &b.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

type IncidentStats struct {
	OpenedInWindow   int      `json:"opened_in_window"`
	ResolvedInWindow int      `json:"resolved_in_window"`
	Active           int      `json:"active"`
	Unacknowledged   int      `json:"unacknowledged"`
	MeanDurationSec  *float64 `json:"mean_duration_seconds"`
	MaxDurationSec   *float64 `json:"max_duration_seconds"`
}

// IncidentStatistics: duration = resolved_at - opened_at for incidents
// resolved inside the window (the basis for time-to-resolve).
func (s *Store) IncidentStatistics(ctx context.Context, wsID string, w Window) (IncidentStats, error) {
	var st IncidentStats
	err := s.Pool.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE opened_at >= $2 AND opened_at < $3),
			count(*) FILTER (WHERE resolved_at >= $2 AND resolved_at < $3),
			count(*) FILTER (WHERE status <> 'resolved'),
			count(*) FILTER (WHERE status = 'open'),
			avg(extract(epoch FROM resolved_at - opened_at)) FILTER (WHERE resolved_at >= $2 AND resolved_at < $3),
			max(extract(epoch FROM resolved_at - opened_at)) FILTER (WHERE resolved_at >= $2 AND resolved_at < $3)
		FROM incidents WHERE workspace_id = $1`, wsID, w.From, w.To).
		Scan(&st.OpenedInWindow, &st.ResolvedInWindow, &st.Active, &st.Unacknowledged, &st.MeanDurationSec, &st.MaxDurationSec)
	return st, err
}

type MonitorStatusCount struct {
	Up, Degraded, Down, Unknown, Paused, Total int
}

func (s *Store) MonitorStatusCounts(ctx context.Context, wsID string) (map[string]int, error) {
	rows, err := s.Pool.Query(ctx, `SELECT CASE WHEN NOT m.enabled THEN 'paused' ELSE COALESCE(st.status, 'unknown') END, count(*)
		FROM monitors m LEFT JOIN monitor_state st ON st.monitor_id = m.id WHERE m.workspace_id = $1 AND m.deleted_at IS NULL GROUP BY 1`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{"up": 0, "degraded": 0, "down": 0, "unknown": 0, "paused": 0}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// Coverage inputs: expected scheduled checks per monitor in the window.
func (s *Store) ExpectedChecks(ctx context.Context, wsID, monitorID string, w Window) (int, error) {
	where, args := "workspace_id = $1", []any{wsID}
	if monitorID != "" {
		where, args = "workspace_id = $1 AND id = $2", []any{wsID, monitorID}
	}
	rows, err := s.Pool.Query(ctx, `SELECT created_at, paused_at, interval_seconds, cardinality(regions), enabled FROM monitors
		WHERE `+where+` AND deleted_at IS NULL`, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	total := 0
	now := time.Now().UTC()
	to := w.To
	if to.After(now) {
		to = now
	}
	for rows.Next() {
		var created time.Time
		var paused *time.Time
		var iv, regions int
		var enabled bool
		if err := rows.Scan(&created, &paused, &iv, &regions, &enabled); err != nil {
			return 0, err
		}
		if enabled {
			paused = nil
		}
		total += domain.ExpectedChecks(w.From, to, created, paused, time.Duration(iv)*time.Second, regions)
	}
	return total, rows.Err()
}

// Service health matrix ------------------------------------------------------

type MatrixCell struct {
	Start    time.Time `json:"start"`
	Checks   int       `json:"checks"`
	Down     int       `json:"down"`
	Degraded int       `json:"degraded"`
}

type ServiceHealth struct {
	ServiceID      string       `json:"service_id"`
	Name           string       `json:"name"`
	Slug           string       `json:"slug"`
	Tier           int          `json:"tier"`
	Status         string       `json:"status"` // worst current monitor status
	MonitorCount   int          `json:"monitor_count"`
	MonitorsDown   int          `json:"monitors_down"`
	Availability   *float64     `json:"availability"`
	P95Ms          *float64     `json:"p95_ms"`
	ActiveIncident *string      `json:"active_incident_id"`
	Cells          []MatrixCell `json:"cells"`
	SLO            *SLOStatus   `json:"slo,omitempty"`
}

type SLOStatus struct {
	AvailabilityTarget      float64  `json:"availability_target"`
	AvailabilityWindowDays  int      `json:"availability_window_days"`
	AvailabilityActual      *float64 `json:"availability_actual"`
	AvailabilityEligible    int      `json:"availability_eligible"`
	ErrorBudgetRemainingPct *float64 `json:"error_budget_remaining_pct"`
	LatencyThresholdMs      int      `json:"latency_threshold_ms"`
	LatencyTarget           float64  `json:"latency_target"`
	LatencyWindowDays       int      `json:"latency_window_days"`
	LatencyActual           *float64 `json:"latency_actual"`
	LatencyEligible         int      `json:"latency_eligible"`
}

func (s *Store) ServiceMatrix(ctx context.Context, wsID string, w Window, rawRetentionDays int) ([]ServiceHealth, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT s.id, s.name, s.slug, s.tier, s.slo_availability_target::float8, s.slo_latency_threshold_ms, s.slo_latency_target::float8,
			count(m.id) FILTER (WHERE m.id IS NOT NULL),
			count(m.id) FILTER (WHERE m.enabled AND st.status = 'down'),
			COALESCE(max(CASE WHEN NOT m.enabled THEN 0 WHEN st.status = 'down' THEN 4 WHEN st.status = 'degraded' THEN 3
				WHEN st.status = 'up' THEN 2 ELSE 1 END), 0),
			(SELECT i.id FROM incidents i WHERE i.service_id = s.id AND i.status <> 'resolved' ORDER BY i.opened_at LIMIT 1)
		FROM services s
		LEFT JOIN monitors m ON m.service_id = s.id AND m.deleted_at IS NULL
		LEFT JOIN monitor_state st ON st.monitor_id = m.id
		WHERE s.workspace_id = $1 GROUP BY s.id ORDER BY s.position, s.name`, wsID)
	if err != nil {
		return nil, err
	}
	var out []ServiceHealth
	idx := map[string]int{}
	for rows.Next() {
		var h ServiceHealth
		var worst int
		slo := &SLOStatus{AvailabilityWindowDays: 30, LatencyWindowDays: 7}
		if err := rows.Scan(&h.ServiceID, &h.Name, &h.Slug, &h.Tier, &slo.AvailabilityTarget, &slo.LatencyThresholdMs, &slo.LatencyTarget,
			&h.MonitorCount, &h.MonitorsDown, &worst, &h.ActiveIncident); err != nil {
			rows.Close()
			return nil, err
		}
		h.Status = map[int]string{0: "paused", 1: "unknown", 2: "up", 3: "degraded", 4: "down"}[worst]
		if h.MonitorCount == 0 {
			h.Status = "unknown"
		}
		h.SLO = slo
		idx[h.ServiceID] = len(out)
		out = append(out, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Window aggregates per service.
	rows, err = s.Pool.Query(ctx, `SELECT m.service_id, count(*) FILTER (WHERE c.outcome <> 'down'), count(*),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY c.latency_ms)
		FROM check_results c JOIN monitors m ON m.id = c.monitor_id
		WHERE c.workspace_id = $1 AND m.service_id IS NOT NULL AND c.trigger IN ('schedule', 'seed') AND c.checked_at >= $2 AND c.checked_at < $3
		GROUP BY 1`, wsID, w.From, w.To)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sid string
		var good, total int
		var p95 *float64
		if err := rows.Scan(&sid, &good, &total, &p95); err != nil {
			rows.Close()
			return nil, err
		}
		if i, ok := idx[sid]; ok && total > 0 {
			a := float64(good) / float64(total) * 100
			out[i].Availability = &a
			out[i].P95Ms = p95
		}
	}
	rows.Close()

	// Matrix cells.
	rows, err = s.Pool.Query(ctx, `SELECT m.service_id, date_bin($4::interval, c.checked_at, $2) AS b, count(*)::int,
			count(*) FILTER (WHERE c.outcome = 'down')::int, count(*) FILTER (WHERE c.outcome = 'degraded')::int
		FROM check_results c JOIN monitors m ON m.id = c.monitor_id
		WHERE c.workspace_id = $1 AND m.service_id IS NOT NULL AND c.trigger IN ('schedule', 'seed') AND c.checked_at >= $2 AND c.checked_at < $3
		GROUP BY 1, 2`, wsID, w.From, w.To, interval(w.MatrixBucket))
	if err != nil {
		return nil, err
	}
	cells := map[string]map[time.Time]MatrixCell{}
	for rows.Next() {
		var sid string
		var c MatrixCell
		if err := rows.Scan(&sid, &c.Start, &c.Checks, &c.Down, &c.Degraded); err != nil {
			rows.Close()
			return nil, err
		}
		if cells[sid] == nil {
			cells[sid] = map[time.Time]MatrixCell{}
		}
		cells[sid][c.Start.UTC()] = c
	}
	rows.Close()
	for i := range out {
		for t := w.From; t.Before(w.To); t = t.Add(w.MatrixBucket) {
			if c, ok := cells[out[i].ServiceID][t]; ok {
				out[i].Cells = append(out[i].Cells, c)
			} else {
				out[i].Cells = append(out[i].Cells, MatrixCell{Start: t})
			}
		}
	}

	if err := s.fillSLO(ctx, wsID, out, rawRetentionDays); err != nil {
		return nil, err
	}
	return out, nil
}

// fillSLO computes per-service SLO attainment.
//
//	Availability SLI (30 days) = good scheduled checks / eligible scheduled checks,
//	  from raw results inside raw retention and hourly rollups before it.
//	Latency SLI (7 days, raw only) = checks with latency <= threshold / checks with a latency.
func (s *Store) fillSLO(ctx context.Context, wsID string, services []ServiceHealth, rawRetentionDays int) error {
	now := time.Now().UTC()
	from := now.Add(-30 * 24 * time.Hour)
	cutoff := now.Add(-time.Duration(rawRetentionDays) * 24 * time.Hour).Truncate(time.Hour)
	rows, err := s.Pool.Query(ctx, `SELECT service_id, sum(good)::bigint, sum(total)::bigint FROM (
			SELECT m.service_id, count(*) FILTER (WHERE c.outcome <> 'down') AS good, count(*) AS total
			FROM check_results c JOIN monitors m ON m.id = c.monitor_id
			WHERE c.workspace_id = $1 AND c.trigger IN ('schedule', 'seed') AND c.checked_at >= greatest($2::timestamptz, $3::timestamptz)
			GROUP BY 1
			UNION ALL
			SELECT m.service_id, sum(r.up + r.degraded), sum(r.total)
			FROM check_rollups_hourly r JOIN monitors m ON m.id = r.monitor_id
			WHERE r.workspace_id = $1 AND r.bucket_start >= $2 AND r.bucket_start < $3
			GROUP BY 1
		) x WHERE service_id IS NOT NULL GROUP BY 1`, wsID, from, cutoff)
	if err != nil {
		return err
	}
	avail := map[string][2]int64{}
	for rows.Next() {
		var sid string
		var good, total int64
		if err := rows.Scan(&sid, &good, &total); err != nil {
			rows.Close()
			return err
		}
		avail[sid] = [2]int64{good, total}
	}
	rows.Close()

	rows, err = s.Pool.Query(ctx, `SELECT m.service_id, s.slo_latency_threshold_ms,
			count(*) FILTER (WHERE c.latency_ms <= s.slo_latency_threshold_ms), count(c.latency_ms)
		FROM check_results c JOIN monitors m ON m.id = c.monitor_id JOIN services s ON s.id = m.service_id
		WHERE c.workspace_id = $1 AND c.trigger IN ('schedule', 'seed') AND c.checked_at >= now() - interval '7 days'
		GROUP BY 1, 2`, wsID)
	if err != nil {
		return err
	}
	lat := map[string][2]int64{}
	for rows.Next() {
		var sid string
		var thr int
		var good, total int64
		if err := rows.Scan(&sid, &thr, &good, &total); err != nil {
			rows.Close()
			return err
		}
		lat[sid] = [2]int64{good, total}
	}
	rows.Close()

	for i := range services {
		slo := services[i].SLO
		if a, ok := avail[services[i].ServiceID]; ok && a[1] > 0 {
			v := float64(a[0]) / float64(a[1]) * 100
			slo.AvailabilityActual = &v
			slo.AvailabilityEligible = int(a[1])
			b := domain.ComputeErrorBudget(slo.AvailabilityTarget, int(a[1]), int(a[1]-a[0]))
			rem := b.RemainingPercent
			slo.ErrorBudgetRemainingPct = &rem
		}
		if l, ok := lat[services[i].ServiceID]; ok && l[1] > 0 {
			v := float64(l[0]) / float64(l[1]) * 100
			slo.LatencyActual = &v
			slo.LatencyEligible = int(l[1])
		}
	}
	return nil
}

// RegionBreakdown per monitor for the window.
type RegionStat struct {
	Region       string   `json:"region"`
	Checks       int      `json:"checks"`
	Availability *float64 `json:"availability"`
	P95Ms        *float64 `json:"p95_ms"`
}

func (s *Store) RegionBreakdown(ctx context.Context, wsID, monitorID string, w Window) ([]RegionStat, error) {
	rows, err := s.Pool.Query(ctx, `SELECT region, count(*)::int, count(*) FILTER (WHERE outcome <> 'down')::int,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms)
		FROM check_results WHERE workspace_id = $1 AND monitor_id = $2 AND trigger IN ('schedule', 'seed') AND checked_at >= $3 AND checked_at < $4
		GROUP BY 1 ORDER BY 1`, wsID, monitorID, w.From, w.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RegionStat
	for rows.Next() {
		var r RegionStat
		var good int
		if err := rows.Scan(&r.Region, &r.Checks, &good, &r.P95Ms); err != nil {
			return nil, err
		}
		if r.Checks > 0 {
			a := float64(good) / float64(r.Checks) * 100
			r.Availability = &a
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
