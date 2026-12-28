// Package service holds command logic: validation, authorisation rules that
// depend on data (e.g. "last owner"), transactions, audit entries and
// activity events. Handlers call services for writes and the store's read
// models for queries. Services work on a pgx pool or transaction directly;
// their rules are covered by integration tests against a real database.
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"sentinel/internal/events"
	"sentinel/internal/model"
	"sentinel/internal/netguard"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/secretbox"
	"sentinel/internal/queue"
	"sentinel/internal/store"
)

var (
	ErrNotFound  = store.ErrNotFound
	ErrForbidden = errors.New("forbidden")
)

// ValidationError carries per-field messages for the API's 422 response.
type ValidationError struct {
	Fields map[string]string
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Fields))
	for k, v := range e.Fields {
		parts = append(parts, k+": "+v)
	}
	return "validation failed: " + strings.Join(parts, "; ")
}

func (e *ValidationError) add(field, msg string) {
	if e.Fields == nil {
		e.Fields = map[string]string{}
	}
	if _, exists := e.Fields[field]; !exists {
		e.Fields[field] = msg
	}
}

func (e *ValidationError) orNil() error {
	if len(e.Fields) == 0 {
		return nil
	}
	return e
}

// ConflictError is a 409 with a human-readable reason.
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

func conflict(format string, a ...any) error { return &ConflictError{Msg: fmt.Sprintf(format, a...)} }

// Actor is the authenticated user acting within one workspace.
type Actor struct {
	UserID        string
	Name          string
	Role          model.Role
	WorkspaceID   string
	WorkspaceSlug string
	IP            string
	RequestID     string
}

func (a Actor) require(min model.Role) error {
	if !a.Role.AtLeast(min) {
		return ErrForbidden
	}
	return nil
}

func (a Actor) audit(action, targetType, targetID string, details map[string]any) store.AuditInput {
	return store.AuditInput{WorkspaceID: a.WorkspaceID, ActorUserID: a.UserID, Action: action, TargetType: targetType,
		TargetID: targetID, IP: a.IP, RequestID: a.RequestID, Details: details}
}

// Enqueuer dispatches a run id to the queue.
type Enqueuer interface {
	Enqueue(ctx context.Context, region, runID string) error
}

var _ Enqueuer = (*queue.Queue)(nil)

// Deps bundles what services need. Store satisfies every repository interface.
type Deps struct {
	Pool        *pgxpool.Pool
	Store       *store.Store
	Box         *secretbox.Box
	Policy      *netguard.Policy
	Queue       Enqueuer
	Pub         events.Publisher
	AppURL      string
	MinInterval int
	MaxMonitors int
	Regions     []string
	LiveNotify  bool
}

func (d *Deps) tx(ctx context.Context, fn func(pgx.Tx) error) error { return db.InTx(ctx, d.Pool, fn) }

// recordEvents stores events inside tx; publish them after commit.
func recordEvents(ctx context.Context, tx pgx.Tx, evs ...*events.Event) error {
	for _, e := range evs {
		if err := events.Record(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}

func publish(ctx context.Context, pub events.Publisher, evs ...*events.Event) {
	out := make([]events.Event, 0, len(evs))
	for _, e := range evs {
		out = append(out, *e)
	}
	pub.Publish(ctx, out...)
}

// AuditInput builds an audit entry for actions handled outside a service.
func (a Actor) AuditInput(action string, details map[string]any) store.AuditInput {
	return a.audit(action, "", "", details)
}
