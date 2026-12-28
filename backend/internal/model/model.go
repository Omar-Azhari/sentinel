// Package model holds plain data types shared by the store, services and API.
// Types with JSON tags are safe to return to authenticated workspace members;
// public status page payloads use separate types in package api.
package model

import (
	"encoding/json"
	"time"
)

type Role string

const (
	RoleOwner    Role = "owner"
	RoleEngineer Role = "engineer"
	RoleViewer   Role = "viewer"
)

func (r Role) rank() int {
	switch r {
	case RoleOwner:
		return 3
	case RoleEngineer:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

// AtLeast reports whether r grants at least the permissions of min.
func (r Role) AtLeast(min Role) bool { return r.rank() >= min.rank() && r.rank() > 0 }

func ValidRole(s string) bool { return Role(s).rank() > 0 }

type Workspace struct {
	ID              string    `json:"id"`
	Slug            string    `json:"slug"`
	Name            string    `json:"name"`
	DisplayTimezone string    `json:"display_timezone"`
	CreatedAt       time.Time `json:"created_at"`
}

type User struct {
	ID           string     `json:"id"`
	Email        string     `json:"email"`
	Name         string     `json:"name"`
	PasswordHash string     `json:"-"`
	LastLoginAt  *time.Time `json:"last_login_at,omitempty"`
}

type Membership struct {
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceSlug string `json:"workspace_slug"`
	WorkspaceName string `json:"workspace_name"`
	Role          Role   `json:"role"`
}

type Member struct {
	UserID   string    `json:"user_id"`
	Name     string    `json:"name"`
	Email    string    `json:"email"`
	Role     Role      `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

type Session struct {
	ID        string
	UserID    string
	CSRFToken string
	ExpiresAt time.Time
}

type Service struct {
	ID                    string  `json:"id"`
	WorkspaceID           string  `json:"workspace_id"`
	Name                  string  `json:"name"`
	Slug                  string  `json:"slug"`
	Description           string  `json:"description"`
	Tier                  int     `json:"tier"`
	OwnerUserID           *string `json:"owner_user_id"`
	SLOAvailabilityTarget float64 `json:"slo_availability_target"`
	SLOLatencyThresholdMs int     `json:"slo_latency_threshold_ms"`
	SLOLatencyTarget      float64 `json:"slo_latency_target"`
	Position              int     `json:"position"`
}

type MonitorConfig struct {
	Headers map[string]string `json:"headers,omitempty"`
}

type Monitor struct {
	ID                  string        `json:"id"`
	WorkspaceID         string        `json:"workspace_id"`
	ServiceID           *string       `json:"service_id"`
	Name                string        `json:"name"`
	Type                string        `json:"type"`
	TargetURL           string        `json:"target_url"`
	Method              string        `json:"method"`
	ExpectedStatus      []int         `json:"expected_status"`
	IntervalSeconds     int           `json:"interval_seconds"`
	TimeoutMs           int           `json:"timeout_ms"`
	DegradedThresholdMs int           `json:"degraded_threshold_ms"`
	FailureThreshold    int           `json:"failure_threshold"`
	RecoveryThreshold   int           `json:"recovery_threshold"`
	Regions             []string      `json:"regions"`
	FollowRedirects     bool          `json:"follow_redirects"`
	Config              MonitorConfig `json:"config"`
	Enabled             bool          `json:"enabled"`
	PausedAt            *time.Time    `json:"paused_at"`
	OwnerUserID         *string       `json:"owner_user_id"`
	NextRunAt           *time.Time    `json:"next_run_at"`
	CreatedAt           time.Time     `json:"created_at"`
	UpdatedAt           time.Time     `json:"updated_at"`
	AuthHeaderName      *string       `json:"auth_header_name"` // value is write-only and never returned
	DeletedAt           *time.Time    `json:"-"`
}

type MonitorState struct {
	Status            string     `json:"status"` // unknown|up|degraded|down; "paused" is derived from Monitor.Enabled
	StatusChangedAt   *time.Time `json:"status_changed_at"`
	LastCheckAt       *time.Time `json:"last_check_at"`
	LastRunID         *string    `json:"last_run_id"`
	LastOutcome       *string    `json:"last_outcome"`
	LastLatencyMs     *int       `json:"last_latency_ms"`
	LastStatusCode    *int       `json:"last_status_code"`
	LastErrorCategory *string    `json:"last_error_category"`
	OpenIncidentID    *string    `json:"open_incident_id"`
}

type RegionState struct {
	Region               string     `json:"region"`
	Status               string     `json:"status"`
	ConsecutiveFailures  int        `json:"consecutive_failures"`
	ConsecutiveSuccesses int        `json:"consecutive_successes"`
	LastScheduledAt      *time.Time `json:"last_scheduled_at"`
	LastCheckedAt        *time.Time `json:"last_checked_at"`
}

type Run struct {
	ID             string     `json:"id"`
	WorkspaceID    string     `json:"workspace_id"`
	MonitorID      string     `json:"monitor_id"`
	Region         string     `json:"region"`
	Trigger        string     `json:"trigger"`
	ScheduledAt    time.Time  `json:"scheduled_at"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	MaxAttempts    int        `json:"max_attempts"`
	ClaimedBy      *string    `json:"claimed_by"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at"`
	EnqueuedAt     *time.Time `json:"enqueued_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	LastError      *string    `json:"last_error"`
	ClaimToken     string     `json:"-"`
}

type CheckResult struct {
	RunID         string          `json:"run_id"`
	MonitorID     string          `json:"monitor_id"`
	Region        string          `json:"region"`
	Trigger       string          `json:"trigger"`
	ScheduledAt   time.Time       `json:"scheduled_at"`
	CheckedAt     time.Time       `json:"checked_at"`
	LatencyMs     *int            `json:"latency_ms"`
	Outcome       string          `json:"outcome"`
	StatusCode    *int            `json:"status_code"`
	ErrorCategory *string         `json:"error_category"`
	ErrorDetail   *string         `json:"error_detail"`
	Timing        json.RawMessage `json:"timing"`
	ResponseBytes *int            `json:"response_bytes"`
	BodyTruncated bool            `json:"body_truncated"`
	Applied       bool            `json:"applied"`
	Synthetic     bool            `json:"synthetic"`
	WorkerID      *string         `json:"worker_id"`
}

type Incident struct {
	ID              string     `json:"id"`
	WorkspaceID     string     `json:"workspace_id"`
	Number          int        `json:"number"`
	MonitorID       *string    `json:"monitor_id"`
	MonitorName     *string    `json:"monitor_name"`
	ServiceID       *string    `json:"service_id"`
	ServiceName     *string    `json:"service_name"`
	Title           string     `json:"title"`
	Severity        string     `json:"severity"`
	Status          string     `json:"status"`
	RecoveryState   string     `json:"recovery_state"`
	OpenedAt        time.Time  `json:"opened_at"`
	FirstFailureAt  *time.Time `json:"first_failure_at"`
	LastFailureAt   *time.Time `json:"last_failure_at"`
	FailureCount    int        `json:"failure_count"`
	TriggerRunID    *string    `json:"trigger_run_id"`
	AcknowledgedAt  *time.Time `json:"acknowledged_at"`
	AcknowledgedBy  *string    `json:"acknowledged_by"`
	AssigneeUserID  *string    `json:"assignee_user_id"`
	AssigneeName    *string    `json:"assignee_name"`
	ResolvedAt      *time.Time `json:"resolved_at"`
	ResolvedBy      *string    `json:"resolved_by"`
	Resolution      *string    `json:"resolution"`
	Synthetic       bool       `json:"synthetic"`
	DurationSeconds int64      `json:"duration_seconds"`
}

type IncidentEvent struct {
	ID          int64           `json:"id"`
	IncidentID  string          `json:"incident_id"`
	At          time.Time       `json:"at"`
	ActorType   string          `json:"actor_type"`
	ActorUserID *string         `json:"actor_user_id"`
	ActorName   *string         `json:"actor_name"`
	Type        string          `json:"type"`
	Visibility  string          `json:"visibility"`
	Body        string          `json:"body"`
	Data        json.RawMessage `json:"data"`
	CheckRunID  *string         `json:"check_run_id"`
}

type WorkspaceEvent struct {
	ID          int64           `json:"id"`
	WorkspaceID string          `json:"workspace_id"`
	At          time.Time       `json:"at"`
	Kind        string          `json:"kind"`
	Severity    string          `json:"severity"`
	SubjectType *string         `json:"subject_type"`
	SubjectID   *string         `json:"subject_id"`
	Summary     string          `json:"summary"`
	Data        json.RawMessage `json:"data"`
}

type Channel struct {
	ID           string    `json:"id"`
	WorkspaceID  string    `json:"workspace_id"`
	Name         string    `json:"name"`
	Type         string    `json:"type"`
	TargetHint   string    `json:"target_hint"`
	DeliveryMode string    `json:"delivery_mode"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	SecretEnc    []byte    `json:"-"`
}

type AlertRule struct {
	ID              string    `json:"id"`
	WorkspaceID     string    `json:"workspace_id"`
	Name            string    `json:"name"`
	Enabled         bool      `json:"enabled"`
	ChannelID       string    `json:"channel_id"`
	ChannelName     string    `json:"channel_name"`
	ServiceID       *string   `json:"service_id"`
	MinSeverity     string    `json:"min_severity"`
	Events          []string  `json:"events"`
	CooldownSeconds int       `json:"cooldown_seconds"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type Notification struct {
	ID               string          `json:"id"`
	RuleID           *string         `json:"rule_id"`
	RuleName         *string         `json:"rule_name"`
	ChannelID        *string         `json:"channel_id"`
	ChannelName      *string         `json:"channel_name"`
	ChannelType      *string         `json:"channel_type"`
	IncidentID       *string         `json:"incident_id"`
	IncidentNumber   *int            `json:"incident_number"`
	EventType        string          `json:"event_type"`
	DedupeKey        string          `json:"dedupe_key"`
	Status           string          `json:"status"`
	SuppressedReason *string         `json:"suppressed_reason"`
	Attempts         int             `json:"attempts"`
	MaxAttempts      int             `json:"max_attempts"`
	NextAttemptAt    time.Time       `json:"next_attempt_at"`
	DeliveredVia     *string         `json:"delivered_via"`
	Subject          string          `json:"subject"`
	Body             string          `json:"body"`
	Payload          json.RawMessage `json:"payload"`
	LastError        *string         `json:"last_error"`
	CreatedAt        time.Time       `json:"created_at"`
	SentAt           *time.Time      `json:"sent_at"`
}

type StatusPage struct {
	ID             string     `json:"id"`
	WorkspaceID    string     `json:"workspace_id"`
	Slug           string     `json:"slug"`
	Title          string     `json:"title"`
	Intro          string     `json:"intro"`
	PublishedTitle *string    `json:"published_title"`
	PublishedIntro *string    `json:"published_intro"`
	PublishedAt    *time.Time `json:"published_at"`
	PublishedBy    *string    `json:"published_by"`
	DraftUpdatedAt time.Time  `json:"draft_updated_at"`
	HasUnpublished bool       `json:"has_unpublished_changes"`
}

type PublicComponent struct {
	ID                   string  `json:"id"`
	ServiceID            string  `json:"service_id"`
	ServiceName          string  `json:"service_name"`
	DisplayName          string  `json:"display_name"`
	Description          string  `json:"description"`
	Position             int     `json:"position"`
	DraftIncluded        bool    `json:"draft_included"`
	Published            bool    `json:"published"`
	PublishedDisplayName *string `json:"published_display_name"`
	PublishedDescription *string `json:"published_description"`
	PublishedPosition    *int    `json:"published_position"`
}

type StatusIncident struct {
	ID               string         `json:"id"`
	StatusPageID     string         `json:"status_page_id"`
	IncidentID       *string        `json:"incident_id"`
	Title            string         `json:"title"`
	Impact           string         `json:"impact"`
	ComponentIDs     []string       `json:"component_ids"`
	CurrentStatus    string         `json:"current_status"`
	CreatedAt        time.Time      `json:"created_at"`
	FirstPublishedAt *time.Time     `json:"first_published_at"`
	ResolvedAt       *time.Time     `json:"resolved_at"`
	Updates          []StatusUpdate `json:"updates"`
}

type StatusUpdate struct {
	ID               string     `json:"id"`
	StatusIncidentID string     `json:"status_incident_id"`
	Status           string     `json:"status"`
	Body             string     `json:"body"`
	State            string     `json:"state"`
	CreatedBy        *string    `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
	PublishedAt      *time.Time `json:"published_at"`
	PublishedBy      *string    `json:"published_by"`
}

type AuditEntry struct {
	ID          int64           `json:"id"`
	ActorUserID *string         `json:"actor_user_id"`
	ActorName   *string         `json:"actor_name"`
	Action      string          `json:"action"`
	TargetType  *string         `json:"target_type"`
	TargetID    *string         `json:"target_id"`
	At          time.Time       `json:"at"`
	IP          *string         `json:"ip"`
	RequestID   *string         `json:"request_id"`
	Details     json.RawMessage `json:"details"`
}

type WorkerHeartbeat struct {
	WorkerID          string     `json:"worker_id"`
	Region            string     `json:"region"`
	Version           string     `json:"version"`
	StartedAt         time.Time  `json:"started_at"`
	LastSeenAt        time.Time  `json:"last_seen_at"`
	Inflight          int        `json:"inflight"`
	Concurrency       int        `json:"concurrency"`
	Processed         int64      `json:"processed"`
	DuplicatesDropped int64      `json:"duplicates_dropped"`
	SchedulerLastTick *time.Time `json:"scheduler_last_tick"`
	SchedulerLagMs    *int       `json:"scheduler_lag_ms"`
}
