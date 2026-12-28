package domain

import (
	"math"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestPercentileMatchesPercentileCont(t *testing.T) {
	// Expected values computed with Postgres:
	// SELECT percentile_cont(p) WITHIN GROUP (ORDER BY v) FROM unnest('{...}'::int[]) v;
	vals := []int{120, 80, 95, 300, 101, 99, 87, 1500, 110, 92}
	cases := map[float64]float64{0: 80, 0.5: 100, 0.95: 960, 1: 1500, 0.25: 92.75}
	for p, want := range cases {
		got, ok := Percentile(vals, p)
		if !ok || !near(got, want) {
			t.Errorf("p%.2f = %v, want %v", p, got, want)
		}
	}
	if _, ok := Percentile(nil, 0.5); ok {
		t.Error("empty input must report no data")
	}
	if v, _ := Percentile([]int{42}, 0.95); v != 42 {
		t.Error("single value")
	}
	if _, ok := Percentile(vals, 1.5); ok {
		t.Error("out of range p")
	}
}

func TestPercentileDoesNotMutateInput(t *testing.T) {
	vals := []int{3, 1, 2}
	Percentile(vals, 0.5)
	if vals[0] != 3 {
		t.Fatal("input mutated")
	}
}

func TestAvailabilityExcludesNoData(t *testing.T) {
	a := ComputeAvailability(0, 0, 0)
	if a.HasData {
		t.Fatal("no checks must be no data, not 0% or 100%")
	}
	a = ComputeAvailability(995, 3, 2)
	if !near(a.Percent, 99.8) || a.Eligible != 1000 {
		t.Fatalf("got %+v", a)
	}
}

func TestExpectedChecks(t *testing.T) {
	from := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	if n := ExpectedChecks(from, to, from.Add(-time.Hour), nil, time.Minute, 2); n != 120 {
		t.Fatalf("want 120 got %d", n)
	}
	created := from.Add(30 * time.Minute)
	if n := ExpectedChecks(from, to, created, nil, time.Minute, 1); n != 30 {
		t.Fatalf("created mid-window: want 30 got %d", n)
	}
	paused := from.Add(15 * time.Minute)
	if n := ExpectedChecks(from, to, from, &paused, time.Minute, 1); n != 15 {
		t.Fatalf("paused: want 15 got %d", n)
	}
}

func TestErrorBudget(t *testing.T) {
	b := ComputeErrorBudget(99.9, 10000, 5)
	if !near(b.AllowedBad, 10) || !near(b.RemainingPercent, 50) {
		t.Fatalf("%+v", b)
	}
	b = ComputeErrorBudget(99.9, 10000, 20)
	if b.RemainingPercent >= 0 {
		t.Fatal("exhausted budget must be negative")
	}
	if ComputeErrorBudget(99.9, 0, 0).HasData {
		t.Fatal("no data")
	}
}

func TestHistogramPercentile(t *testing.T) {
	counts := make([]int, len(LatencyBucketBounds)+1)
	for _, ms := range []int{40, 45, 60, 90, 90, 120, 130, 140, 800, 12000} {
		counts[BucketIndex(ms)]++
	}
	if p, _ := HistogramPercentile(counts, 0.5, 12000); p != 100 {
		t.Fatalf("p50 = %d", p)
	}
	if p, _ := HistogramPercentile(counts, 1, 12000); p != 12000 {
		t.Fatalf("p100 = %d", p)
	}
	if _, ok := HistogramPercentile(make([]int, 3), 0.5, 0); ok {
		t.Fatal("empty")
	}
}

func TestPublicComponentStatus(t *testing.T) {
	cases := []struct {
		in   []Status
		want string
	}{
		{nil, "no_data"},
		{[]Status{StatusUnknown}, "no_data"},
		{[]Status{StatusUp, StatusUp}, "operational"},
		{[]Status{StatusUp, StatusDegraded}, "degraded_performance"},
		{[]Status{StatusUp, StatusDown}, "partial_outage"},
		{[]Status{StatusDown, StatusDown, StatusUnknown}, "major_outage"},
	}
	for _, c := range cases {
		if got := PublicComponentStatus(c.in); got != c.want {
			t.Errorf("%v => %s want %s", c.in, got, c.want)
		}
	}
}
