package domain

import (
	"math"
	"sort"
	"time"
)

// Percentile returns the p-th percentile (0..1) using linear interpolation
// between closest ranks. This matches Postgres percentile_cont, so
// Go-side and SQL-side figures agree. values need not be sorted.
func Percentile(values []int, p float64) (float64, bool) {
	if len(values) == 0 || p < 0 || p > 1 || math.IsNaN(p) {
		return 0, false
	}
	s := append([]int(nil), values...)
	sort.Ints(s)
	if len(s) == 1 {
		return float64(s[0]), true
	}
	rank := p * float64(len(s)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	frac := rank - float64(lo)
	return float64(s[lo]) + frac*float64(s[hi]-s[lo]), true
}

// Availability is computed from observed checks only:
//
//	availability = (up + degraded) / (up + degraded + down)
//
// Periods with no eligible checks (paused monitors, skipped slots, worker
// outages) are excluded rather than counted as failures, and are reported
// separately as coverage. Manual "run now" checks are recorded but are not
// eligible, so they cannot inflate or deflate availability.
type Availability struct {
	Eligible int
	Good     int
	Bad      int
	Percent  float64
	HasData  bool
}

func ComputeAvailability(up, degraded, down int) Availability {
	a := Availability{Eligible: up + degraded + down, Good: up + degraded, Bad: down}
	if a.Eligible == 0 {
		return a
	}
	a.HasData = true
	a.Percent = float64(a.Good) / float64(a.Eligible) * 100
	return a
}

// ExpectedChecks estimates how many scheduled checks should have run in
// [from, to) for a monitor created at createdAt, ignoring time after pausedAt.
// Used to report coverage (observed / expected); it is an estimate because
// interval edits inside the window are not replayed.
func ExpectedChecks(from, to, createdAt time.Time, pausedAt *time.Time, interval time.Duration, regions int) int {
	if interval <= 0 || regions <= 0 {
		return 0
	}
	start := from
	if createdAt.After(start) {
		start = createdAt
	}
	end := to
	if pausedAt != nil && pausedAt.Before(end) {
		end = *pausedAt
	}
	if !end.After(start) {
		return 0
	}
	return int(end.Sub(start)/interval) * regions
}

// ErrorBudget for an availability-style SLO over a window of checks.
//
//	allowed bad = (1 - target) × eligible
//	remaining   = 1 - bad / allowed bad   (negative when the budget is exhausted)
type ErrorBudget struct {
	TargetPercent    float64
	Eligible         int
	Bad              int
	AllowedBad       float64
	RemainingPercent float64
	HasData          bool
}

func ComputeErrorBudget(targetPercent float64, eligible, bad int) ErrorBudget {
	b := ErrorBudget{TargetPercent: targetPercent, Eligible: eligible, Bad: bad}
	if eligible == 0 {
		return b
	}
	b.HasData = true
	b.AllowedBad = (1 - targetPercent/100) * float64(eligible)
	if b.AllowedBad <= 0 {
		if bad == 0 {
			b.RemainingPercent = 100
		} else {
			b.RemainingPercent = -100
		}
		return b
	}
	b.RemainingPercent = (1 - float64(bad)/b.AllowedBad) * 100
	return b
}

// LatencyBucketBounds (ms) for hourly rollup histograms. The final implicit
// bucket is +Inf.
var LatencyBucketBounds = []int{25, 50, 75, 100, 150, 200, 300, 400, 500, 750, 1000, 1500, 2000, 3000, 5000, 10000}

// BucketIndex returns the histogram slot for a latency.
func BucketIndex(ms int) int {
	for i, b := range LatencyBucketBounds {
		if ms <= b {
			return i
		}
	}
	return len(LatencyBucketBounds)
}

// HistogramPercentile approximates a percentile from bucket counts by
// returning the upper bound of the bucket containing the rank (conservative:
// never under-reports). The +Inf bucket reports the observed max.
func HistogramPercentile(counts []int, p float64, max int) (int, bool) {
	total := 0
	for _, c := range counts {
		total += c
	}
	if total == 0 {
		return 0, false
	}
	target := int(math.Ceil(p * float64(total)))
	if target < 1 {
		target = 1
	}
	cum := 0
	for i, c := range counts {
		cum += c
		if cum >= target {
			if i < len(LatencyBucketBounds) {
				return LatencyBucketBounds[i], true
			}
			return max, true
		}
	}
	return max, true
}

// PublicComponentStatus maps the statuses of a service's monitors to the
// vocabulary shown on public status pages.
func PublicComponentStatus(statuses []Status) string {
	if len(statuses) == 0 {
		return "no_data"
	}
	down, degraded, known := 0, 0, 0
	for _, s := range statuses {
		switch s {
		case StatusDown:
			down++
			known++
		case StatusDegraded:
			degraded++
			known++
		case StatusUp:
			known++
		}
	}
	switch {
	case known == 0:
		return "no_data"
	case down > 0 && down == known:
		return "major_outage"
	case down > 0:
		return "partial_outage"
	case degraded > 0:
		return "degraded_performance"
	default:
		return "operational"
	}
}
