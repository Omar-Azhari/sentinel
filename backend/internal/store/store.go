// Package store contains Postgres repositories and read models. Commands that
// enforce business rules live in package service and call these methods,
// usually inside a transaction; list/stat queries are called by the API
// directly. Every method that reads workspace data takes the workspace ID and
// filters by it, so tenant isolation is enforced in SQL and not only in handlers.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/model"
	"sentinel/internal/platform/db"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	Pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

func notFound(err error) error {
	if db.IsNoRows(err) {
		return ErrNotFound
	}
	return err
}

// Users, sessions, workspaces ----------------------------------------------

func (s *Store) UserByEmail(ctx context.Context, email string) (model.User, error) {
	var u model.User
	err := s.Pool.QueryRow(ctx, `SELECT id, email, name, password_hash, last_login_at FROM users WHERE lower(email) = lower($1)`,
		strings.TrimSpace(email)).Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.LastLoginAt)
	return u, notFound(err)
}

func (s *Store) Memberships(ctx context.Context, userID string) ([]model.Membership, error) {
	rows, err := s.Pool.Query(ctx, `SELECT w.id, w.slug, w.name, m.role FROM memberships m JOIN workspaces w ON w.id = m.workspace_id
		WHERE m.user_id = $1 ORDER BY w.name`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.Membership, error) {
		var m model.Membership
		err := r.Scan(&m.WorkspaceID, &m.WorkspaceSlug, &m.WorkspaceName, &m.Role)
		return m, err
	})
}

// WorkspaceForMember resolves a workspace slug only if the user is a member.
// Non-members get ErrNotFound, never a hint that the workspace exists.
func (s *Store) WorkspaceForMember(ctx context.Context, slug, userID string) (model.Workspace, model.Role, error) {
	var w model.Workspace
	var role model.Role
	err := s.Pool.QueryRow(ctx, `SELECT w.id, w.slug, w.name, w.display_timezone, w.created_at, m.role
		FROM workspaces w JOIN memberships m ON m.workspace_id = w.id AND m.user_id = $2 WHERE w.slug = $1`, slug, userID).
		Scan(&w.ID, &w.Slug, &w.Name, &w.DisplayTimezone, &w.CreatedAt, &role)
	return w, role, notFound(err)
}

func (s *Store) CreateSession(ctx context.Context, userID string, tokenHash []byte, csrf string, expires time.Time, ip, ua string) error {
	if len(ua) > 300 {
		ua = ua[:300]
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, csrf_token, expires_at, ip, user_agent) VALUES ($1, $2, $3, $4, $5, $6)`,
		tokenHash, userID, csrf, expires, ip, ua)
	if err == nil {
		_, err = s.Pool.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, userID)
	}
	return err
}

// SessionByToken returns the session and user for a token hash, sliding
// last_seen_at at most once a minute.
func (s *Store) SessionByToken(ctx context.Context, tokenHash []byte) (model.Session, model.User, error) {
	var sess model.Session
	var u model.User
	err := s.Pool.QueryRow(ctx, `UPDATE sessions SET last_seen_at = CASE WHEN last_seen_at < now() - interval '1 minute' THEN now() ELSE last_seen_at END
		FROM users u WHERE sessions.token_hash = $1 AND sessions.expires_at > now() AND u.id = sessions.user_id
		RETURNING sessions.id, sessions.user_id, sessions.csrf_token, sessions.expires_at, u.id, u.email, u.name`, tokenHash).
		Scan(&sess.ID, &sess.UserID, &sess.CSRFToken, &sess.ExpiresAt, &u.ID, &u.Email, &u.Name)
	return sess, u, notFound(err)
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id)
	return err
}

func (s *Store) Members(ctx context.Context, wsID string) ([]model.Member, error) {
	rows, err := s.Pool.Query(ctx, `SELECT u.id, u.name, u.email, m.role, m.created_at FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'engineer' THEN 1 ELSE 2 END, u.name`, wsID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.Member, error) {
		var m model.Member
		err := r.Scan(&m.UserID, &m.Name, &m.Email, &m.Role, &m.JoinedAt)
		return m, err
	})
}

func (s *Store) MemberRole(ctx context.Context, q db.Querier, wsID, userID string) (model.Role, error) {
	var r model.Role
	err := q.QueryRow(ctx, `SELECT role FROM memberships WHERE workspace_id = $1 AND user_id = $2`, wsID, userID).Scan(&r)
	return r, notFound(err)
}

func (s *Store) Services(ctx context.Context, wsID string) ([]model.Service, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, workspace_id, name, slug, description, tier, owner_user_id, slo_availability_target,
		slo_latency_threshold_ms, slo_latency_target, position FROM services WHERE workspace_id = $1 ORDER BY position, name`, wsID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.Service, error) {
		var v model.Service
		err := r.Scan(&v.ID, &v.WorkspaceID, &v.Name, &v.Slug, &v.Description, &v.Tier, &v.OwnerUserID, &v.SLOAvailabilityTarget,
			&v.SLOLatencyThresholdMs, &v.SLOLatencyTarget, &v.Position)
		return v, err
	})
}

// Audit ---------------------------------------------------------------------

type AuditInput struct {
	WorkspaceID string
	ActorUserID string
	Action      string
	TargetType  string
	TargetID    string
	IP          string
	RequestID   string
	Details     map[string]any
}

func (s *Store) Audit(ctx context.Context, q db.Querier, in AuditInput) error {
	if q == nil {
		q = s.Pool
	}
	details, _ := json.Marshal(in.Details)
	if in.Details == nil {
		details = []byte("{}")
	}
	_, err := q.Exec(ctx, `INSERT INTO audit_log (workspace_id, actor_user_id, action, target_type, target_id, ip, request_id, details)
		VALUES (NULLIF($1,'')::uuid, NULLIF($2,'')::uuid, $3, NULLIF($4,''), NULLIF($5,'')::uuid, NULLIF($6,''), NULLIF($7,''), $8)`,
		in.WorkspaceID, in.ActorUserID, in.Action, in.TargetType, in.TargetID, in.IP, in.RequestID, details)
	return err
}

func (s *Store) AuditLog(ctx context.Context, wsID string, limit int) ([]model.AuditEntry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT a.id, a.actor_user_id, u.name, a.action, a.target_type, a.target_id, a.at, a.ip, a.request_id, a.details
		FROM audit_log a LEFT JOIN users u ON u.id = a.actor_user_id WHERE a.workspace_id = $1 ORDER BY a.id DESC LIMIT $2`, wsID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.AuditEntry, error) {
		var a model.AuditEntry
		err := r.Scan(&a.ID, &a.ActorUserID, &a.ActorName, &a.Action, &a.TargetType, &a.TargetID, &a.At, &a.IP, &a.RequestID, &a.Details)
		return a, err
	})
}

// Workspace events ----------------------------------------------------------

func (s *Store) Events(ctx context.Context, wsID string, afterID int64, limit int) ([]model.WorkspaceEvent, error) {
	q := `SELECT id, workspace_id, at, kind, severity, subject_type, subject_id, summary, data FROM workspace_events WHERE workspace_id = $1`
	var rows pgx.Rows
	var err error
	if afterID > 0 {
		rows, err = s.Pool.Query(ctx, q+` AND id > $2 ORDER BY id ASC LIMIT $3`, wsID, afterID, limit)
	} else {
		rows, err = s.Pool.Query(ctx, q+` ORDER BY id DESC LIMIT $2`, wsID, limit)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (model.WorkspaceEvent, error) {
		var e model.WorkspaceEvent
		err := r.Scan(&e.ID, &e.WorkspaceID, &e.At, &e.Kind, &e.Severity, &e.SubjectType, &e.SubjectID, &e.Summary, &e.Data)
		return e, err
	})
}
