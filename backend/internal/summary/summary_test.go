package summary

import (
	"strings"
	"testing"
	"time"

	"sentinel/internal/model"
)

func check(region, outcome string, at time.Time, latency int) model.CheckResult {
	c := model.CheckResult{RunID: at.Format(time.RFC3339Nano) + region, Region: region, Trigger: "schedule", CheckedAt: at, Outcome: outcome}
	l := latency
	c.LatencyMs = &l
	if outcome == "down" {
		code, cat := 503, "http_status"
		c.StatusCode, c.ErrorCategory = &code, &cat
	}
	return c
}

func TestFailureModeCountsOnlyTheIncidentWindow(t *testing.T) {
	first := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)
	resolved := first.Add(5 * time.Minute)
	inc := model.Incident{Number: 7, Status: "resolved", OpenedAt: first.Add(30 * time.Second), FirstFailureAt: &first, ResolvedAt: &resolved, FailureCount: 3}

	var checks []model.CheckResult
	// An earlier, unrelated failure inside the context window must not be
	// counted as part of this incident.
	checks = append(checks, check("syd", "down", first.Add(-40*time.Minute), 10))
	for i := 1; i <= 30; i++ {
		checks = append(checks, check("syd", "up", first.Add(-time.Duration(i)*time.Minute), 40))
	}
	checks = append(checks,
		check("syd", "down", first, 10),
		check("syd", "down", first.Add(30*time.Second), 10),
		check("syd", "down", first.Add(60*time.Second), 10),
		check("syd", "up", first.Add(90*time.Second), 40),
		// After resolution: ignored.
		check("syd", "down", resolved.Add(time.Minute), 10),
	)

	s := Build(Input{Incident: inc, Checks: checks, WindowChecks: 4, WindowFailed: 3, Regions: []string{"syd"}, Now: resolved.Add(2 * time.Minute)})
	if len(s.Hypotheses) == 0 {
		t.Fatal("want a failure-mode hypothesis")
	}
	if got := s.Hypotheses[0].Statement; !strings.HasPrefix(got, "3 of 3 failing checks received HTTP 503") {
		t.Fatalf("statement = %q, want it to count only the 3 failures in the window", got)
	}
	if !strings.Contains(s.Overview, "3 of the 4 scheduled checks") {
		t.Fatalf("overview = %q", s.Overview)
	}
	for _, f := range s.Facts {
		if f.Label == "First failed check" && (f.At == nil || !f.At.Equal(first)) {
			t.Fatalf("first failed check fact = %+v, want at %s", f, first)
		}
	}
}

func TestLatencyTrendUsesChecksBeforeFirstFailure(t *testing.T) {
	first := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)
	inc := model.Incident{Number: 8, Status: "open", OpenedAt: first.Add(time.Minute), FirstFailureAt: &first}
	var checks []model.CheckResult
	for i := 11; i <= 40; i++ { // baseline 11-40 minutes before: 40 ms
		checks = append(checks, check("syd", "up", first.Add(-time.Duration(i)*time.Minute), 40))
	}
	for i := 1; i <= 9; i++ { // last ten minutes: 400 ms
		checks = append(checks, check("syd", "up", first.Add(-time.Duration(i)*time.Minute), 400))
	}
	checks = append(checks, check("syd", "down", first, 10))

	s := Build(Input{Incident: inc, Checks: checks, WindowChecks: 1, WindowFailed: 1, Regions: []string{"syd"}, Now: first.Add(2 * time.Minute)})
	found := false
	for _, h := range s.Hypotheses {
		if strings.HasPrefix(h.Statement, "Median latency rose from 40 ms to 400 ms") {
			found = true
		}
	}
	if !found {
		t.Fatalf("want a latency-trend hypothesis, got %+v", s.Hypotheses)
	}
}
