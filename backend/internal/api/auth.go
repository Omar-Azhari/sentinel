package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"sentinel/internal/auth"
	"sentinel/internal/model"
	"sentinel/internal/store"
)

const sessionTTL = 12 * time.Hour

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type sessionResponse struct {
	User        model.User         `json:"user"`
	CSRFToken   string             `json:"csrf_token"`
	ExpiresAt   time.Time          `json:"expires_at"`
	Memberships []model.Membership `json:"memberships"`
	DemoMode    bool               `json:"demo_mode"`
	Environment string             `json:"environment"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	if !s.originAllowed(r) {
		return errCSRF
	}
	var in loginRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email == "" || in.Password == "" || len(email) > 254 || len(in.Password) > 256 {
		return &badRequest{msg: "Email and password are required."}
	}
	// Two buckets: per client IP and per account, so one attacker cannot lock
	// out a user from elsewhere faster than they could guess.
	if err := s.Limiter.Allow(r.Context(), "login-ip", c.ip, 10, time.Minute); err != nil {
		return err
	}
	if err := s.Limiter.Allow(r.Context(), "login-email", email, 5, time.Minute); err != nil {
		return err
	}
	u, err := s.Store.UserByEmail(r.Context(), email)
	if errors.Is(err, store.ErrNotFound) {
		auth.BurnVerify(in.Password) // equalise timing for unknown accounts
		return s.loginFailed(w, r, c, email)
	}
	if err != nil {
		return err
	}
	ok, err := auth.VerifyPassword(u.PasswordHash, in.Password)
	if err != nil || !ok {
		return s.loginFailed(w, r, c, email)
	}
	raw, hash, err := auth.NewToken()
	if err != nil {
		return err
	}
	csrf, _, err := auth.NewToken()
	if err != nil {
		return err
	}
	expires := time.Now().Add(sessionTTL)
	if err := s.Store.CreateSession(r.Context(), u.ID, hash, csrf, expires, c.ip, r.UserAgent()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: raw, Path: "/", Expires: expires, MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteLaxMode})
	_ = s.Store.Audit(r.Context(), nil, store.AuditInput{ActorUserID: u.ID, Action: "auth.login", TargetType: "user", TargetID: u.ID, IP: c.ip, RequestID: c.reqID})
	ms, err := s.Store.Memberships(r.Context(), u.ID)
	if err != nil {
		return err
	}
	u.PasswordHash = ""
	writeJSON(w, http.StatusOK, sessionResponse{User: u, CSRFToken: csrf, ExpiresAt: expires, Memberships: ms, DemoMode: s.Cfg.DemoMode, Environment: s.Cfg.Env})
	return nil
}

func (s *Server) loginFailed(w http.ResponseWriter, r *http.Request, c *reqCtx, email string) error {
	_ = s.Store.Audit(r.Context(), nil, store.AuditInput{Action: "auth.login_failed", IP: c.ip, RequestID: c.reqID,
		Details: map[string]any{"email_domain": domainOf(email)}})
	writeJSON(w, http.StatusUnauthorized, errorBody("invalid_credentials", "Email or password is incorrect.", c.reqID, nil))
	return nil
}

func domainOf(email string) string {
	if i := strings.LastIndex(email, "@"); i >= 0 {
		return email[i+1:]
	}
	return ""
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	if err := s.Store.DeleteSession(r.Context(), c.session.ID); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteLaxMode})
	_ = s.Store.Audit(r.Context(), nil, store.AuditInput{ActorUserID: c.user.ID, Action: "auth.logout", IP: c.ip, RequestID: c.reqID})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
	ms, err := s.Store.Memberships(r.Context(), c.user.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, sessionResponse{User: c.user, CSRFToken: c.session.CSRFToken, ExpiresAt: c.session.ExpiresAt,
		Memberships: ms, DemoMode: s.Cfg.DemoMode, Environment: s.Cfg.Env})
	return nil
}
