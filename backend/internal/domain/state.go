// Package domain holds Sentinel's pure business rules: the per-region check
// state machine, monitor aggregation, incident decisions and transitions.
// Nothing here touches I/O, so every rule is unit-testable.
package domain

import (
	"errors"
	"time"
)

// Outcome is the classification of a single check result.
type Outcome string

const (
	OutcomeUp       Outcome = "up"
	OutcomeDegraded Outcome = "degraded" // responded as expected but slower than the degraded threshold
	OutcomeDown     Outcome = "down"
)

// Status is the confirmed state of a region or monitor.
type Status string

const (
	StatusUnknown  Status = "unknown" // no confirmed state yet (new, or re-confirming after manual resolve)
	StatusUp       Status = "up"
	StatusDegraded Status = "degraded"
	StatusDown     Status = "down"
)

// Thresholds control confirmation. Failure: consecutive failed scheduled
// checks before a region is Down. Recovery: consecutive successful checks
// before a Down region is considered recovered.
type Thresholds struct {
	Failure  int
	Recovery int
}

// RegionState is the state machine for one monitor in one region.
type RegionState struct {
	Region               string
	Status               Status
	ConsecutiveFailures  int
	ConsecutiveSuccesses int
	LastScheduledAt      time.Time
}

// ApplyResult folds one scheduled check result into the region state.
// Results whose scheduled time is not after the last applied result are
// ignored (applied=false): a late duplicate or out-of-order delivery can
// never move the state machine backwards.
func ApplyResult(s RegionState, outcome Outcome, scheduledAt time.Time, th Thresholds) (next RegionState, applied bool) {
	if !s.LastScheduledAt.IsZero() && !scheduledAt.After(s.LastScheduledAt) {
		return s, false
	}
	if s.Status == "" {
		s.Status = StatusUnknown
	}
	s.LastScheduledAt = scheduledAt
	switch outcome {
	case OutcomeDown:
		s.ConsecutiveFailures++
		s.ConsecutiveSuccesses = 0
		if s.ConsecutiveFailures >= th.Failure {
			s.Status = StatusDown
		}
	case OutcomeUp, OutcomeDegraded:
		s.ConsecutiveSuccesses++
		s.ConsecutiveFailures = 0
		if s.Status == StatusDown {
			if s.ConsecutiveSuccesses >= th.Recovery {
				s.Status = Status(outcome)
			}
		} else {
			s.Status = Status(outcome)
		}
	}
	return s, true
}

// Aggregate returns the monitor status as the worst confirmed region status:
// down > degraded > up > unknown. Any single confirmed-down region makes the
// monitor down (quorum of one); see docs/adr/0003-incident-state-machine.md.
func Aggregate(regions []RegionState) Status {
	rank := map[Status]int{StatusUnknown: 0, StatusUp: 1, StatusDegraded: 2, StatusDown: 3}
	out := StatusUnknown
	for _, r := range regions {
		if rank[r.Status] > rank[out] {
			out = r.Status
		}
	}
	return out
}

// RecoveryState describes an open incident's progress back to health.
func RecoveryState(regions []RegionState) string {
	if Aggregate(regions) != StatusDown {
		return "recovered"
	}
	for _, r := range regions {
		if r.Status == StatusDown && r.ConsecutiveSuccesses == 0 {
			return "failing"
		}
	}
	return "recovering"
}

// IncidentAction is what the engine must do after a state change.
type IncidentAction int

const (
	IncidentNone IncidentAction = iota
	IncidentOpen
	IncidentAutoResolve
)

// DecideIncident is evaluated after every applied scheduled result. Opening
// is idempotent with respect to an existing open incident (deduplication),
// and the database additionally enforces one unresolved incident per monitor.
func DecideIncident(aggregate Status, hasOpenIncident bool) IncidentAction {
	switch {
	case aggregate == StatusDown && !hasOpenIncident:
		return IncidentOpen
	case aggregate != StatusDown && hasOpenIncident:
		return IncidentAutoResolve
	default:
		return IncidentNone
	}
}

// ResetAfterManualResolve implements the documented manual-resolution rule:
// when a person resolves an incident while checks are still failing, every
// region's failure counter restarts at zero and confirmed-down regions return
// to Unknown. A new incident opens only after Failure *new* consecutive
// failures, so continuing failure is never silently ignored, but an incident
// is not immediately re-opened by the very next check either.
func ResetAfterManualResolve(regions []RegionState) []RegionState {
	out := make([]RegionState, len(regions))
	for i, r := range regions {
		r.ConsecutiveFailures = 0
		r.ConsecutiveSuccesses = 0
		if r.Status == StatusDown {
			r.Status = StatusUnknown
		}
		out[i] = r
	}
	return out
}

// Incident lifecycle -------------------------------------------------------

type IncidentStatus string

const (
	IncidentStatusOpen         IncidentStatus = "open"
	IncidentStatusAcknowledged IncidentStatus = "acknowledged"
	IncidentStatusResolved     IncidentStatus = "resolved"
)

type IncidentCommand string

const (
	CmdAcknowledge IncidentCommand = "acknowledge"
	CmdResolve     IncidentCommand = "resolve"
	CmdAssign      IncidentCommand = "assign"
	CmdNote        IncidentCommand = "note"
	CmdSeverity    IncidentCommand = "severity"
)

var (
	ErrInvalidTransition = errors.New("invalid incident transition")
	ErrNoop              = errors.New("incident already in requested state")
)

// CheckCommand validates a user command against the incident status. ErrNoop
// lets callers make repeated acknowledgements idempotent.
func CheckCommand(from IncidentStatus, cmd IncidentCommand) error {
	switch cmd {
	case CmdAcknowledge:
		switch from {
		case IncidentStatusOpen:
			return nil
		case IncidentStatusAcknowledged:
			return ErrNoop
		}
		return ErrInvalidTransition
	case CmdResolve:
		if from == IncidentStatusResolved {
			return ErrInvalidTransition
		}
		return nil
	case CmdAssign, CmdSeverity:
		if from == IncidentStatusResolved {
			return ErrInvalidTransition
		}
		return nil
	case CmdNote:
		return nil // notes are allowed after resolution for follow-up
	}
	return ErrInvalidTransition
}

// Severity ------------------------------------------------------------------

type Severity string

const (
	Sev1 Severity = "sev1"
	Sev2 Severity = "sev2"
	Sev3 Severity = "sev3"
)

func ValidSeverity(s string) bool { return s == "sev1" || s == "sev2" || s == "sev3" }

// SeverityForTier maps service criticality tiers to default incident severity.
func SeverityForTier(tier int) Severity {
	switch tier {
	case 1:
		return Sev1
	case 3:
		return Sev3
	default:
		return Sev2
	}
}

// SeverityAtLeast reports whether s is at least as severe as min (sev1 is most severe).
func SeverityAtLeast(s, min Severity) bool {
	rank := map[Severity]int{Sev1: 1, Sev2: 2, Sev3: 3}
	rs, ok1 := rank[s]
	rm, ok2 := rank[min]
	return ok1 && ok2 && rs <= rm
}
