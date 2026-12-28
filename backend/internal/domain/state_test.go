package domain

import (
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)

func at(i int) time.Time { return t0.Add(time.Duration(i) * 10 * time.Second) }

func TestApplyResultConfirmsFailureAfterThreshold(t *testing.T) {
	th := Thresholds{Failure: 3, Recovery: 2}
	s := RegionState{Region: "syd", Status: StatusUp}
	var applied bool
	for i, want := range []Status{StatusUp, StatusUp, StatusDown} {
		s, applied = ApplyResult(s, OutcomeDown, at(i+1), th)
		if !applied {
			t.Fatalf("result %d not applied", i)
		}
		if s.Status != want {
			t.Fatalf("after %d failures: status %s, want %s", i+1, s.Status, want)
		}
	}
	if s.ConsecutiveFailures != 3 {
		t.Fatalf("failures = %d", s.ConsecutiveFailures)
	}
}

func TestApplyResultRecoveryNeedsThreshold(t *testing.T) {
	th := Thresholds{Failure: 1, Recovery: 2}
	s, _ := ApplyResult(RegionState{}, OutcomeDown, at(1), th)
	if s.Status != StatusDown {
		t.Fatalf("want down, got %s", s.Status)
	}
	s, _ = ApplyResult(s, OutcomeUp, at(2), th)
	if s.Status != StatusDown {
		t.Fatalf("one success must not recover; got %s", s.Status)
	}
	if RecoveryState([]RegionState{s}) != "recovering" {
		t.Fatalf("want recovering")
	}
	s, _ = ApplyResult(s, OutcomeDegraded, at(3), th)
	if s.Status != StatusDegraded {
		t.Fatalf("want degraded after recovery, got %s", s.Status)
	}
}

func TestFailureStreakResetBySuccess(t *testing.T) {
	th := Thresholds{Failure: 3, Recovery: 1}
	s := RegionState{Status: StatusUp}
	s, _ = ApplyResult(s, OutcomeDown, at(1), th)
	s, _ = ApplyResult(s, OutcomeDown, at(2), th)
	s, _ = ApplyResult(s, OutcomeUp, at(3), th)
	s, _ = ApplyResult(s, OutcomeDown, at(4), th)
	if s.Status != StatusUp || s.ConsecutiveFailures != 1 {
		t.Fatalf("flapping must not confirm: %+v", s)
	}
}

func TestStaleAndDuplicateResultsIgnored(t *testing.T) {
	th := Thresholds{Failure: 1, Recovery: 1}
	s, _ := ApplyResult(RegionState{}, OutcomeUp, at(5), th)
	if _, applied := ApplyResult(s, OutcomeDown, at(5), th); applied {
		t.Fatal("duplicate scheduled_at must not apply")
	}
	if _, applied := ApplyResult(s, OutcomeDown, at(4), th); applied {
		t.Fatal("older result must not apply")
	}
}

func TestAggregateWorstRegionWins(t *testing.T) {
	cases := []struct {
		in   []Status
		want Status
	}{
		{nil, StatusUnknown},
		{[]Status{StatusUnknown, StatusUp}, StatusUp},
		{[]Status{StatusUp, StatusDegraded}, StatusDegraded},
		{[]Status{StatusUp, StatusDown, StatusDegraded}, StatusDown},
	}
	for _, c := range cases {
		var rs []RegionState
		for _, s := range c.in {
			rs = append(rs, RegionState{Status: s})
		}
		if got := Aggregate(rs); got != c.want {
			t.Errorf("Aggregate(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestDecideIncident(t *testing.T) {
	cases := []struct {
		agg  Status
		open bool
		want IncidentAction
	}{
		{StatusDown, false, IncidentOpen},
		{StatusDown, true, IncidentNone}, // dedupe: already open
		{StatusUp, true, IncidentAutoResolve},
		{StatusDegraded, true, IncidentAutoResolve},
		{StatusUnknown, false, IncidentNone},
		{StatusUp, false, IncidentNone},
	}
	for _, c := range cases {
		if got := DecideIncident(c.agg, c.open); got != c.want {
			t.Errorf("DecideIncident(%s,%v) = %v want %v", c.agg, c.open, got, c.want)
		}
	}
}

func TestManualResolveRuleRequiresFreshFailures(t *testing.T) {
	th := Thresholds{Failure: 3, Recovery: 2}
	s := RegionState{Status: StatusUp}
	for i := 1; i <= 4; i++ {
		s, _ = ApplyResult(s, OutcomeDown, at(i), th)
	}
	if DecideIncident(Aggregate([]RegionState{s}), false) != IncidentOpen {
		t.Fatal("expected incident to open")
	}
	// Engineer resolves manually while still failing.
	rs := ResetAfterManualResolve([]RegionState{s})
	if rs[0].Status != StatusUnknown || rs[0].ConsecutiveFailures != 0 {
		t.Fatalf("reset state wrong: %+v", rs[0])
	}
	if rs[0].LastScheduledAt != s.LastScheduledAt {
		t.Fatal("reset must keep ordering watermark")
	}
	s = rs[0]
	for i := 5; i <= 6; i++ {
		s, _ = ApplyResult(s, OutcomeDown, at(i), th)
		if DecideIncident(Aggregate([]RegionState{s}), false) != IncidentNone {
			t.Fatalf("incident reopened after only %d new failures", i-4)
		}
	}
	s, _ = ApplyResult(s, OutcomeDown, at(7), th)
	if DecideIncident(Aggregate([]RegionState{s}), false) != IncidentOpen {
		t.Fatal("third new failure must open a new incident")
	}
}

func TestMultiRegionRecoveryState(t *testing.T) {
	regions := []RegionState{{Region: "syd", Status: StatusDown}, {Region: "sin", Status: StatusUp}}
	if RecoveryState(regions) != "failing" {
		t.Fatal("want failing")
	}
	regions[0].ConsecutiveSuccesses = 1
	if RecoveryState(regions) != "recovering" {
		t.Fatal("want recovering")
	}
	regions[0].Status = StatusUp
	if RecoveryState(regions) != "recovered" {
		t.Fatal("want recovered")
	}
}

func TestIncidentCommands(t *testing.T) {
	if err := CheckCommand(IncidentStatusOpen, CmdAcknowledge); err != nil {
		t.Fatal(err)
	}
	if err := CheckCommand(IncidentStatusAcknowledged, CmdAcknowledge); !errors.Is(err, ErrNoop) {
		t.Fatalf("second ack should be a no-op, got %v", err)
	}
	if err := CheckCommand(IncidentStatusResolved, CmdAcknowledge); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal("ack after resolve must fail")
	}
	if err := CheckCommand(IncidentStatusResolved, CmdResolve); !errors.Is(err, ErrInvalidTransition) {
		t.Fatal("double resolve must fail")
	}
	if err := CheckCommand(IncidentStatusResolved, CmdNote); err != nil {
		t.Fatal("notes allowed after resolution")
	}
	if err := CheckCommand(IncidentStatusResolved, CmdAssign); err == nil {
		t.Fatal("assign after resolve must fail")
	}
}

func TestSeverity(t *testing.T) {
	if SeverityForTier(1) != Sev1 || SeverityForTier(2) != Sev2 || SeverityForTier(3) != Sev3 || SeverityForTier(9) != Sev2 {
		t.Fatal("tier mapping")
	}
	if !SeverityAtLeast(Sev1, Sev2) || SeverityAtLeast(Sev3, Sev2) || !SeverityAtLeast(Sev2, Sev2) {
		t.Fatal("severity ordering")
	}
}
