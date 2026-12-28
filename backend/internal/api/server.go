// Package api is Sentinel's HTTP interface: JSON endpoints under /api, an SSE
// stream per workspace, and the public status payload. Routing uses the Go
// standard library ServeMux (method + wildcard patterns).
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"sentinel/internal/config"
	"sentinel/internal/events"
	"sentinel/internal/model"
	"sentinel/internal/platform/logx"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/queue"
	"sentinel/internal/service"
	"sentinel/internal/store"
)

const sessionCookie = "sentinel_session"

type Server struct {
	Cfg        *config.Config
	Pool       *pgxpool.Pool
	RDB        *redis.Client
	Store      *store.Store
	Queue      *queue.Queue
	Hub        *events.Hub
	Log        *slog.Logger
	Metrics    *metrics.Registry
	Limiter    *Limiter
	Monitors   *service.MonitorService
	Incidents  *service.IncidentService
	Status     *service.StatusPageService
	Alerts     *service.AlertService
	Workspaces *service.WorkspaceService

	mux        *http.ServeMux
	reqTotal   *metrics.Counter
	reqDur     *metrics.Histogram
	sseGauge   *metrics.Gauge
	sseMu      sync.Mutex
	ssePerUser map[string]int
}

func New(cfg *config.Config, pool *pgxpool.Pool, rdb *redis.Client, st *store.Store, q *queue.Queue, hub *events.Hub,
	log *slog.Logger, reg *metrics.Registry, deps *service.Deps) *Server {
	s := &Server{Cfg: cfg, Pool: pool, RDB: rdb, Store: st, Queue: q, Hub: hub, Log: log, Metrics: reg,
		Limiter:    NewLimiter(rdb, log),
		Monitors:   &service.MonitorService{Deps: deps},
		Incidents:  &service.IncidentService{Deps: deps},
		Status:     &service.StatusPageService{Deps: deps},
		Alerts:     &service.AlertService{Deps: deps},
		Workspaces: &service.WorkspaceService{Deps: deps},
		mux:        http.NewServeMux(),
		ssePerUser: map[string]int{},
	}
	s.reqTotal = reg.Counter("sentinel_http_requests_total", "HTTP requests", "route", "method", "code")
	s.reqDur = reg.Histogram("sentinel_http_request_duration_seconds", "HTTP request duration", metrics.DefaultLatencyBuckets, "route")
	s.sseGauge = reg.Gauge("sentinel_sse_clients", "Open SSE connections")
	s.routes()
	return s
}

// Handler returns the full middleware chain.
func (s *Server) Handler() http.Handler {
	return s.withRequestID(s.withRecover(s.withLogging(s.withSecurityHeaders(s.mux))))
}

// reqCtx is the authenticated context passed to handlers.
type reqCtx struct {
	user    model.User
	session model.Session
	ws      model.Workspace
	role    model.Role
	ip      string
	reqID   string
}

func (c *reqCtx) actor() service.Actor {
	return service.Actor{UserID: c.user.ID, Name: c.user.Name, Role: c.role, WorkspaceID: c.ws.ID, WorkspaceSlug: c.ws.Slug, IP: c.ip, RequestID: c.reqID}
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, c *reqCtx) error

// public routes: no session.
func (s *Server) public(pattern string, h handlerFunc) {
	s.mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &reqCtx{ip: s.clientIP(r), reqID: requestID(r)}
		if err := h(w, r, c); err != nil {
			s.writeError(w, r, err)
		}
	}))
}

// authed routes: valid session, CSRF on unsafe methods.
func (s *Server) authed(pattern string, h handlerFunc) {
	s.mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := s.authenticate(r)
		if err == nil {
			err = h(w, r, c)
		}
		if err != nil {
			s.writeError(w, r, err)
		}
	}))
}

// ws routes: authed + workspace membership + minimum role. Non-members get
// 404 so workspace slugs cannot be probed.
func (s *Server) ws(pattern string, min model.Role, h handlerFunc) {
	s.authed(pattern, func(w http.ResponseWriter, r *http.Request, c *reqCtx) error {
		wsObj, role, err := s.Store.WorkspaceForMember(r.Context(), r.PathValue("ws"), c.user.ID)
		if err != nil {
			return err
		}
		c.ws, c.role = wsObj, role
		if !role.AtLeast(min) {
			return &forbiddenError{role: role, need: min}
		}
		*r = *r.WithContext(logx.WithAttrs(r.Context(), "workspace", wsObj.Slug, "user_id", c.user.ID))
		if isUnsafe(r.Method) {
			if err := s.Limiter.Allow(r.Context(), "mutations", c.user.ID, 120, time.Minute); err != nil {
				return err
			}
		}
		return h(w, r, c)
	})
}

type forbiddenError struct{ role, need model.Role }

func (e *forbiddenError) Error() string {
	return fmt.Sprintf("Your role (%s) cannot perform this action; %s or higher is required.", e.role, e.need)
}

var errUnauthenticated = errors.New("unauthenticated")
var errCSRF = errors.New("csrf")

func isUnsafe(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

func (s *Server) authenticate(r *http.Request) (*reqCtx, error) {
	ck, err := r.Cookie(sessionCookie)
	if err != nil || ck.Value == "" || len(ck.Value) > 100 {
		return nil, errUnauthenticated
	}
	sess, user, err := s.Store.SessionByToken(r.Context(), hashToken(ck.Value))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errUnauthenticated
		}
		return nil, err
	}
	if isUnsafe(r.Method) {
		if !constantEq(r.Header.Get("X-CSRF-Token"), sess.CSRFToken) || !s.originAllowed(r) {
			return nil, errCSRF
		}
	}
	return &reqCtx{user: user, session: sess, ip: s.clientIP(r), reqID: requestID(r)}, nil
}

// originAllowed rejects cross-site unsafe requests. Browsers always send
// Origin on cross-origin POST/PATCH/DELETE; same-origin requests may omit it.
func (s *Server) originAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	for _, o := range s.Cfg.AllowedOrigins {
		if strings.EqualFold(o, origin) {
			return true
		}
	}
	return false
}

func (s *Server) clientIP(r *http.Request) string {
	if s.Cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			return strings.TrimSpace(strings.Split(xff, ",")[0])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Middleware ------------------------------------------------------------------

type ctxKeyRequestID struct{}

var reqIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

func (s *Server) withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !reqIDRe.MatchString(id) {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), ctxKeyRequestID{}, id)
		ctx = logx.WithAttrs(ctx, "request_id", id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func requestID(r *http.Request) string {
	id, _ := r.Context().Value(ctxKeyRequestID{}).(string)
	return id
}

func (s *Server) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				logx.FromContext(r.Context(), s.Log).Error("panic", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				writeJSON(w, http.StatusInternalServerError, errorBody("internal", "Internal error. Reference: "+requestID(r), requestID(r), nil))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		if !strings.HasSuffix(r.URL.Path, "/stream") {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
		}
		next.ServeHTTP(rec, r)
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		dur := time.Since(start)
		code := rec.status
		if code == 0 {
			code = 200
		}
		s.reqTotal.Inc(route, r.Method, fmt.Sprint(code))
		s.reqDur.Observe(dur.Seconds(), route)
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			return
		}
		lvl := slog.LevelInfo
		if code >= 500 {
			lvl = slog.LevelError
		}
		logx.FromContext(r.Context(), s.Log).Log(r.Context(), lvl, "http request", "method", r.Method, "route", route,
			"path", r.URL.Path, "status", code, "duration_ms", dur.Milliseconds(), "bytes", rec.bytes)
	})
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/public/") {
			h.Set("Cache-Control", "no-store")
		}
		if s.Cfg.CookieSecure {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}
