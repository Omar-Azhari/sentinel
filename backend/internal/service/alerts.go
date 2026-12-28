package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"sentinel/internal/domain"
	"sentinel/internal/model"
	"sentinel/internal/netguard"
	"sentinel/internal/notify"
)

type AlertService struct{ *Deps }

type ChannelInput struct {
	Name         *string `json:"name"`
	Type         *string `json:"type"`
	Address      *string `json:"address"` // email or URL; write-only
	DeliveryMode *string `json:"delivery_mode"`
	Enabled      *bool   `json:"enabled"`
}

func maskAddress(typ, addr string) string {
	if typ == "email" {
		at := strings.LastIndex(addr, "@")
		if at <= 0 {
			return "***"
		}
		return addr[:1] + "•••" + addr[at:]
	}
	// URL: show host only.
	if i := strings.Index(addr, "://"); i >= 0 {
		rest := addr[i+3:]
		if j := strings.IndexAny(rest, "/?"); j >= 0 {
			rest = rest[:j]
		}
		return rest + "/•••"
	}
	return "•••"
}

func (s *AlertService) validateAddress(ctx context.Context, typ, addr string, ve *ValidationError) {
	switch typ {
	case "email":
		a, err := mail.ParseAddress(addr)
		if err != nil || a.Address != addr || len(addr) > 254 {
			ve.add("address", "Enter a single valid email address.")
		}
	case "webhook", "slack":
		u, err := s.Policy.ValidateURL(addr)
		if err == nil && u.Scheme != "https" && !s.Policy.Allowlisted(u.Host) {
			err = fmt.Errorf("%w: webhooks must use https", netguard.ErrInvalidURL)
		}
		if err == nil {
			err = s.Policy.CheckResolved(ctx, u)
		}
		if errors.Is(err, netguard.ErrBlockedDestination) {
			ve.add("address", "Webhook destination is not allowed (private, loopback or metadata address).")
		} else if err != nil {
			ve.add("address", strings.TrimPrefix(err.Error(), "invalid monitor URL: "))
		}
	default:
		ve.add("type", "Type must be email, webhook or slack.")
	}
}

func (s *AlertService) CreateChannel(ctx context.Context, actor Actor, in ChannelInput) (string, error) {
	if err := actor.require(model.RoleOwner); err != nil {
		return "", err
	}
	ve := &ValidationError{}
	c := model.Channel{WorkspaceID: actor.WorkspaceID, DeliveryMode: "local_outbox", Enabled: true}
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if c.Name == "" || len(c.Name) > 80 {
		ve.add("name", "Name is required (1–80 characters).")
	}
	if in.Type != nil {
		c.Type = *in.Type
	}
	addr := ""
	if in.Address != nil {
		addr = strings.TrimSpace(*in.Address)
	}
	s.validateAddress(ctx, c.Type, addr, ve)
	if in.DeliveryMode != nil {
		c.DeliveryMode = *in.DeliveryMode
	}
	if c.DeliveryMode != "local_outbox" && c.DeliveryMode != "live" {
		ve.add("delivery_mode", "Delivery mode must be local_outbox or live.")
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	if err := ve.orNil(); err != nil {
		return "", err
	}
	c.TargetHint = maskAddress(c.Type, addr)
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		id, err = s.Store.InsertChannel(ctx, tx, c, func(id string) ([]byte, error) { return s.Box.Seal([]byte(addr), []byte(id)) })
		if err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("channel.create", "channel", id, map[string]any{"type": c.Type, "delivery_mode": c.DeliveryMode}))
	})
	return id, err
}

func (s *AlertService) UpdateChannel(ctx context.Context, actor Actor, id string, in ChannelInput) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		c, err := s.Store.Channel(ctx, tx, actor.WorkspaceID, id)
		if err != nil {
			return err
		}
		ve := &ValidationError{}
		if in.Name != nil {
			c.Name = strings.TrimSpace(*in.Name)
			if c.Name == "" || len(c.Name) > 80 {
				ve.add("name", "Name is required (1–80 characters).")
			}
		}
		if in.Type != nil && *in.Type != c.Type {
			ve.add("type", "Channel type cannot change; create a new channel.")
		}
		if in.Address != nil {
			addr := strings.TrimSpace(*in.Address)
			s.validateAddress(ctx, c.Type, addr, ve)
			if len(ve.Fields) == 0 {
				enc, err := s.Box.Seal([]byte(addr), []byte(id))
				if err != nil {
					return err
				}
				c.SecretEnc = enc
				c.TargetHint = maskAddress(c.Type, addr)
			}
		}
		if in.DeliveryMode != nil {
			if *in.DeliveryMode != "local_outbox" && *in.DeliveryMode != "live" {
				ve.add("delivery_mode", "Delivery mode must be local_outbox or live.")
			}
			c.DeliveryMode = *in.DeliveryMode
		}
		if in.Enabled != nil {
			c.Enabled = *in.Enabled
		}
		if err := ve.orNil(); err != nil {
			return err
		}
		if err := s.Store.UpdateChannel(ctx, tx, c); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("channel.update", "channel", id, map[string]any{"delivery_mode": c.DeliveryMode, "enabled": c.Enabled}))
	})
}

func (s *AlertService) DeleteChannel(ctx context.Context, actor Actor, id string) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	if err := s.Store.DeleteChannel(ctx, actor.WorkspaceID, id); err != nil {
		return err
	}
	return s.Store.Audit(ctx, nil, actor.audit("channel.delete", "channel", id, nil))
}

// TestChannel writes a one-off outbox row the notifier delivers like any other.
func (s *AlertService) TestChannel(ctx context.Context, actor Actor, id string) (string, error) {
	if err := actor.require(model.RoleOwner); err != nil {
		return "", err
	}
	c, err := s.Store.Channel(ctx, nil, actor.WorkspaceID, id)
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]any{"event": "test", "channel": c.Name, "sent_by": actor.Name})
	var nid string
	err = s.Pool.QueryRow(ctx, `INSERT INTO notification_attempts (workspace_id, channel_id, event_type, dedupe_key, subject, body, payload)
		VALUES ($1, $2, 'test', $3, $4, $5, $6) RETURNING id`, actor.WorkspaceID, id,
		fmt.Sprintf("test:%s:%d", id, time.Now().UnixNano()), "[TEST] Sentinel test notification",
		fmt.Sprintf("Test notification for channel %q, requested by %s.", c.Name, actor.Name), payload).Scan(&nid)
	if err == nil {
		_ = s.Store.Audit(ctx, nil, actor.audit("channel.test", "channel", id, nil))
	}
	return nid, err
}

type RuleInput struct {
	Name            *string  `json:"name"`
	Enabled         *bool    `json:"enabled"`
	ChannelID       *string  `json:"channel_id"`
	ServiceID       *string  `json:"service_id"`
	MinSeverity     *string  `json:"min_severity"`
	Events          []string `json:"events"`
	CooldownSeconds *int     `json:"cooldown_seconds"`
}

func (s *AlertService) applyRule(ctx context.Context, actor Actor, r *model.AlertRule, in RuleInput, creating bool) error {
	ve := &ValidationError{}
	if in.Name != nil {
		r.Name = strings.TrimSpace(*in.Name)
	}
	if r.Name == "" || len(r.Name) > 80 {
		ve.add("name", "Name is required (1–80 characters).")
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
	if in.ChannelID != nil {
		r.ChannelID = *in.ChannelID
	}
	if creating && in.ChannelID == nil {
		ve.add("channel_id", "Choose a channel.")
	} else if _, err := s.Store.Channel(ctx, nil, actor.WorkspaceID, r.ChannelID); err != nil {
		ve.add("channel_id", "Channel not found in this workspace.")
	}
	if in.ServiceID != nil {
		if *in.ServiceID == "" {
			r.ServiceID = nil
		} else if ok, _ := s.Store.ServiceInWorkspace(ctx, s.Pool, actor.WorkspaceID, *in.ServiceID); !ok {
			ve.add("service_id", "Service not found in this workspace.")
		} else {
			v := *in.ServiceID
			r.ServiceID = &v
		}
	}
	if in.MinSeverity != nil {
		r.MinSeverity = *in.MinSeverity
	}
	if !domain.ValidSeverity(r.MinSeverity) {
		ve.add("min_severity", "Minimum severity must be sev1, sev2 or sev3.")
	}
	if in.Events != nil {
		r.Events = slices.Compact(slices.Sorted(slices.Values(in.Events)))
	}
	if len(r.Events) == 0 {
		ve.add("events", "Select at least one event.")
	}
	for _, e := range r.Events {
		if !notify.ValidEvent(e) {
			ve.add("events", fmt.Sprintf("Unknown event %q.", e))
		}
	}
	if in.CooldownSeconds != nil {
		r.CooldownSeconds = *in.CooldownSeconds
	}
	if r.CooldownSeconds < 0 || r.CooldownSeconds > 86400 {
		ve.add("cooldown_seconds", "Cooldown must be 0–86400 seconds.")
	}
	return ve.orNil()
}

func (s *AlertService) CreateRule(ctx context.Context, actor Actor, in RuleInput) (string, error) {
	if err := actor.require(model.RoleOwner); err != nil {
		return "", err
	}
	r := model.AlertRule{WorkspaceID: actor.WorkspaceID, Enabled: true, MinSeverity: "sev3",
		Events: []string{notify.EventOpened, notify.EventResolved}, CooldownSeconds: 900}
	if err := s.applyRule(ctx, actor, &r, in, true); err != nil {
		return "", err
	}
	id, err := s.Store.InsertRule(ctx, r)
	if err == nil {
		_ = s.Store.Audit(ctx, nil, actor.audit("alert_rule.create", "alert_rule", id, map[string]any{"name": r.Name}))
	}
	return id, err
}

func (s *AlertService) UpdateRule(ctx context.Context, actor Actor, id string, in RuleInput) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	r, err := s.Store.Rule(ctx, actor.WorkspaceID, id)
	if err != nil {
		return err
	}
	if err := s.applyRule(ctx, actor, &r, in, false); err != nil {
		return err
	}
	if err := s.Store.UpdateRule(ctx, r); err != nil {
		return err
	}
	return s.Store.Audit(ctx, nil, actor.audit("alert_rule.update", "alert_rule", id, nil))
}

func (s *AlertService) DeleteRule(ctx context.Context, actor Actor, id string) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	if err := s.Store.DeleteRule(ctx, actor.WorkspaceID, id); err != nil {
		return err
	}
	return s.Store.Audit(ctx, nil, actor.audit("alert_rule.delete", "alert_rule", id, nil))
}

// Workspace administration ---------------------------------------------------

type WorkspaceService struct{ *Deps }

func (s *WorkspaceService) UpdateSettings(ctx context.Context, actor Actor, name, tz *string) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	ve := &ValidationError{}
	if name != nil && (strings.TrimSpace(*name) == "" || len(*name) > 80) {
		ve.add("name", "Name is required (1–80 characters).")
	}
	if tz != nil {
		if _, err := time.LoadLocation(*tz); err != nil || *tz == "" || *tz == "Local" {
			ve.add("display_timezone", "Use an IANA time zone such as Australia/Sydney.")
		}
	}
	if err := ve.orNil(); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, `UPDATE workspaces SET name = COALESCE($2, name), display_timezone = COALESCE($3, display_timezone) WHERE id = $1`,
		actor.WorkspaceID, trimPtr(name), tz)
	if err == nil {
		_ = s.Store.Audit(ctx, nil, actor.audit("workspace.update", "workspace", actor.WorkspaceID, map[string]any{"name": name, "timezone": tz}))
	}
	return err
}

// SetRole changes a member's role. A workspace must always keep an owner.
func (s *WorkspaceService) SetRole(ctx context.Context, actor Actor, userID string, role model.Role) error {
	if err := actor.require(model.RoleOwner); err != nil {
		return err
	}
	if !model.ValidRole(string(role)) {
		return &ValidationError{Fields: map[string]string{"role": "Role must be owner, engineer or viewer."}}
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var owners int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM memberships WHERE workspace_id = $1 AND role = 'owner'`, actor.WorkspaceID).Scan(&owners); err != nil {
			return err
		}
		current, err := s.Store.MemberRole(ctx, tx, actor.WorkspaceID, userID)
		if err != nil {
			return err
		}
		if current == model.RoleOwner && role != model.RoleOwner && owners <= 1 {
			return conflict("A workspace must keep at least one owner.")
		}
		if _, err := tx.Exec(ctx, `UPDATE memberships SET role = $3 WHERE workspace_id = $1 AND user_id = $2`, actor.WorkspaceID, userID, role); err != nil {
			return err
		}
		return s.Store.Audit(ctx, tx, actor.audit("member.role", "user", userID, map[string]any{"from": current, "to": role}))
	})
}

func trimPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	return &v
}

func mustJSONb(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
