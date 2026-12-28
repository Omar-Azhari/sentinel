package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sentinel/internal/api"
	"sentinel/internal/checker"
	"sentinel/internal/config"
	"sentinel/internal/domain"
	"sentinel/internal/engine"
	"sentinel/internal/events"
	"sentinel/internal/netguard"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/queue"
	"sentinel/internal/service"
	"sentinel/internal/store"
	"sentinel/internal/testutil"
)

const origin = "http://app.test"

type stack struct {
	t      *testing.T
	srv    *httptest.Server
	acme   testutil.Fixture
	other  testutil.Fixture
	engine *engine.Engine
}

func newStack(t *testing.T) *stack {
	pool := testutil.DB(t, "api")
	testutil.Reset(t, pool)
	rdb, _ := testutil.Redis(t)
	cfg := &config.Config{Env: "test", AllowedOrigins: []string{origin}, Regions: []string{"syd"}, MinIntervalSeconds: 30,
		MaxMonitorsPerWorkspace: 5, RawRetentionDays: 14, PublicURL: origin}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.New(pool)
	q := queue.New(rdb)
	hub := events.NewHub(log)
	pub := events.NopPublisher{}
	policy := netguard.NewPolicy(nil)
	policy.Lookup = testutil.PublicDNS
	deps := &service.Deps{Pool: pool, Store: st, Box: testutil.Box(t), Policy: policy, Queue: q, Pub: pub,
		AppURL: origin, MinInterval: 30, MaxMonitors: 5, Regions: cfg.Regions}
	s := api.New(cfg, pool, rdb, st, q, hub, log, metrics.NewRegistry(), deps)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &stack{t: t, srv: srv, acme: testutil.Workspace(t, pool, "acme"), other: testutil.Workspace(t, pool, "globex"),
		engine: &engine.Engine{Pool: pool, Pub: pub}}
}

type client struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
}

func (s *stack) anon() *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: s.t, base: s.srv.URL, hc: &http.Client{Jar: jar}}
}

func (s *stack) login(email string) *client {
	c := s.anon()
	var out struct {
		CSRFToken string `json:"csrf_token"`
	}
	if code := c.do("POST", "/api/auth/login", map[string]string{"email": email, "password": testutil.Password}, &out); code != 200 {
		s.t.Fatalf("login %s: %d", email, code)
	}
	c.csrf = out.CSRFToken
	return c
}

func (c *client) do(method, path string, body any, out any) int {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", origin)
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode
}

type apiErr struct {
	Error struct {
		Code   string            `json:"code"`
		Fields map[string]string `json:"fields"`
	} `json:"error"`
}

func validMonitor(url string) map[string]any {
	return map[string]any{"name": "Checkout health", "target_url": url, "interval_seconds": 60, "timeout_ms": 5000}
}

func TestAuthenticationAndCSRF(t *testing.T) {
	s := newStack(t)
	anon := s.anon()
	if code := anon.do("GET", "/api/w/acme/monitors", nil, nil); code != 401 {
		t.Fatalf("unauthenticated list = %d, want 401", code)
	}
	var e apiErr
	if code := anon.do("POST", "/api/auth/login", map[string]string{"email": "engineer@acme.test", "password": "wrong"}, &e); code != 401 || e.Error.Code != "invalid_credentials" {
		t.Fatalf("bad password = %d %q", code, e.Error.Code)
	}
	c := s.login("engineer@acme.test")
	token := c.csrf
	c.csrf = ""
	if code := c.do("POST", "/api/w/acme/monitors", validMonitor("https://example.com/"), &e); code != 403 || e.Error.Code != "csrf_failed" {
		t.Fatalf("missing CSRF = %d %q, want 403 csrf_failed", code, e.Error.Code)
	}
	c.csrf = token
	// Cross-site origin is refused even with a valid token.
	req, _ := http.NewRequest("POST", s.srv.URL+"/api/w/acme/monitors/bulk", strings.NewReader(`{"ids":[],"action":"pause"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("X-CSRF-Token", token)
	resp, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin POST = %d, want 403", resp.StatusCode)
	}
	if code := c.do("POST", "/api/auth/logout", nil, nil); code != 204 {
		t.Fatalf("logout = %d", code)
	}
	if code := c.do("GET", "/api/auth/session", nil, nil); code != 401 {
		t.Fatalf("session after logout = %d, want 401", code)
	}
}

func TestLoginIsRateLimitedPerAccount(t *testing.T) {
	s := newStack(t)
	c := s.anon()
	codes := map[int]int{}
	for i := 0; i < 7; i++ {
		codes[c.do("POST", "/api/auth/login", map[string]string{"email": "owner@acme.test", "password": "nope"}, nil)]++
	}
	if codes[429] == 0 {
		t.Fatalf("no 429 after 7 failed logins: %v", codes)
	}
}

func TestRolePermissions(t *testing.T) {
	s := newStack(t)
	viewer, engineer, owner := s.login("viewer@acme.test"), s.login("engineer@acme.test"), s.login("owner@acme.test")
	var e apiErr
	if code := viewer.do("POST", "/api/w/acme/monitors", validMonitor("https://example.com/"), &e); code != 403 || e.Error.Code != "forbidden" {
		t.Fatalf("viewer create = %d %q, want 403", code, e.Error.Code)
	}
	if code := viewer.do("GET", "/api/w/acme/monitors", nil, nil); code != 200 {
		t.Fatalf("viewer list = %d", code)
	}
	var created struct {
		Monitor struct{ ID string } `json:"monitor"`
	}
	if code := engineer.do("POST", "/api/w/acme/monitors", validMonitor("https://example.com/health"), &created); code != 201 {
		t.Fatalf("engineer create = %d", code)
	}
	id := created.Monitor.ID
	if code := engineer.do("DELETE", "/api/w/acme/monitors/"+id, nil, nil); code != 403 {
		t.Fatalf("engineer delete = %d, want 403 (owner only)", code)
	}
	if code := engineer.do("POST", "/api/w/acme/alert-rules", map[string]any{"name": "x"}, nil); code != 403 {
		t.Fatalf("engineer create rule = %d, want 403", code)
	}
	if code := owner.do("DELETE", "/api/w/acme/monitors/"+id, nil, nil); code != 204 {
		t.Fatalf("owner delete = %d, want 204", code)
	}
}

func TestWorkspaceIsolation(t *testing.T) {
	s := newStack(t)
	acme := s.login("engineer@acme.test")
	globex := s.login("owner@globex.test")
	m := s.acme.Monitor(t, "secret", testutil.MonitorOpts{})
	// Not a member: 404 so the slug cannot be probed.
	if code := globex.do("GET", "/api/w/acme/monitors", nil, nil); code != 404 {
		t.Fatalf("other tenant list = %d, want 404", code)
	}
	// Member of globex, but asking for an acme monitor id through globex.
	if code := globex.do("GET", "/api/w/globex/monitors/"+m, nil, nil); code != 404 {
		t.Fatalf("cross-tenant monitor = %d, want 404", code)
	}
	if code := globex.do("PATCH", "/api/w/globex/monitors/"+m, map[string]any{"name": "pwned"}, nil); code != 404 {
		t.Fatalf("cross-tenant patch = %d, want 404", code)
	}
	if code := globex.do("POST", "/api/w/globex/monitors/bulk", map[string]any{"ids": []string{m}, "action": "pause"}, nil); code != 200 {
		t.Fatalf("bulk = %d", code)
	}
	if n := testutil.Count(t, s.acme.Pool, `SELECT count(*) FROM monitors WHERE id = $1 AND enabled`, m); n != 1 {
		t.Fatal("other tenant paused an acme monitor via bulk action")
	}
	var list struct {
		Items []struct{ ID string } `json:"items"`
	}
	acme.do("GET", "/api/w/acme/monitors", nil, &list)
	if len(list.Items) != 1 {
		t.Fatalf("acme sees %d monitors, want 1", len(list.Items))
	}
	// Malformed ids are 404, not 500.
	if code := acme.do("GET", "/api/w/acme/monitors/not-a-uuid", nil, nil); code != 404 {
		t.Fatalf("malformed id = %d, want 404", code)
	}
}

func TestMonitorValidationAndSSRF(t *testing.T) {
	s := newStack(t)
	c := s.login("engineer@acme.test")
	cases := map[string]struct {
		body  map[string]any
		field string
	}{
		"metadata IP":       {validMonitor("http://169.254.169.254/latest/meta-data/"), "target_url"},
		"loopback":          {validMonitor("http://127.0.0.1:8080/"), "target_url"},
		"localhost name":    {validMonitor("http://localhost/"), "target_url"},
		"private range":     {validMonitor("http://10.0.0.5/"), "target_url"},
		"credentials":       {validMonitor("https://user:pass@example.com/"), "target_url"},
		"non-http scheme":   {validMonitor("file:///etc/passwd"), "target_url"},
		"ipv6 mapped":       {validMonitor("http://[::ffff:127.0.0.1]/"), "target_url"},
		"dns to private":    {validMonitor("https://rebind.attacker.example/"), "target_url"},
		"dns mixed answers": {validMonitor("https://mixed.attacker.example/"), "target_url"},
		"unresolvable":      {validMonitor("https://nope.invalid/"), "target_url"},
		"interval too low":  {map[string]any{"name": "x", "target_url": "https://example.com", "interval_seconds": 5}, "interval_seconds"},
		"timeout too large": {map[string]any{"name": "x", "target_url": "https://example.com", "interval_seconds": 30, "timeout_ms": 30000}, "timeout_ms"},
		"forbidden header":  {map[string]any{"name": "x", "target_url": "https://example.com", "headers": map[string]string{"Host": "internal"}}, "headers"},
		"empty name":        {map[string]any{"name": "", "target_url": "https://example.com"}, "name"},
	}
	for name, tc := range cases {
		var e apiErr
		code := c.do("POST", "/api/w/acme/monitors", tc.body, &e)
		if code != 422 {
			t.Errorf("%s: status %d, want 422", name, code)
			continue
		}
		if _, ok := e.Error.Fields[tc.field]; !ok {
			t.Errorf("%s: fields %v, want %q", name, e.Error.Fields, tc.field)
		}
	}
	// Unknown fields and oversized bodies are rejected.
	if code := c.do("POST", "/api/w/acme/monitors", map[string]any{"name": "x", "target_url": "https://example.com", "admin": true}, nil); code != 400 {
		t.Fatalf("unknown field = %d, want 400", code)
	}
	big := map[string]any{"name": strings.Repeat("a", 70<<10), "target_url": "https://example.com"}
	if code := c.do("POST", "/api/w/acme/monitors", big, nil); code != 413 {
		t.Fatalf("oversized body = %d, want 413", code)
	}
	// Workspace monitor limit (5 in this test config).
	for i := 0; i < 5; i++ {
		if code := c.do("POST", "/api/w/acme/monitors", validMonitor("https://example.com/"), nil); code != 201 {
			t.Fatalf("create %d = %d", i, code)
		}
	}
	if code := c.do("POST", "/api/w/acme/monitors", validMonitor("https://example.com/"), nil); code != 422 && code != 409 {
		t.Fatalf("over limit = %d, want 409/422", code)
	}
}

func TestSecretHeaderIsWriteOnly(t *testing.T) {
	s := newStack(t)
	c := s.login("engineer@acme.test")
	body := validMonitor("https://example.com/")
	body["auth_header_name"] = "X-Api-Key"
	body["auth_header_value"] = "super-secret-value"
	var raw json.RawMessage
	if code := c.do("POST", "/api/w/acme/monitors", body, &raw); code != 201 {
		t.Fatalf("create = %d %s", code, raw)
	}
	if strings.Contains(string(raw), "super-secret-value") {
		t.Fatal("secret header value returned by API")
	}
	var stored []byte
	if err := s.acme.Pool.QueryRow(context.Background(), `SELECT header_value_enc FROM monitor_secrets`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte("super-secret-value")) {
		t.Fatal("secret stored in plaintext")
	}
	var list json.RawMessage
	c.do("GET", "/api/w/acme/monitors", nil, &list)
	if strings.Contains(string(list), "super-secret-value") {
		t.Fatal("secret header value in list response")
	}
}

// TestManualResolveDuringOngoingFailure documents the rule: resolving while
// the monitor is still failing resets counters; a new incident opens only
// after failure_threshold new consecutive failures.
func TestManualResolveDuringOngoingFailure(t *testing.T) {
	s := newStack(t)
	c := s.login("engineer@acme.test")
	m := s.acme.Monitor(t, "Checkout", testutil.MonitorOpts{FailureThreshold: 2})
	at := time.Now().UTC().Add(-time.Hour)
	step := func(o domain.Outcome) engine.Outcome {
		at = at.Add(30 * time.Second)
		var ref engine.RunRef
		ref.WorkspaceID, ref.MonitorID, ref.Region, ref.Trigger, ref.ScheduledAt = s.acme.WorkspaceID, m, "syd", "schedule", at
		if err := s.acme.Pool.QueryRow(context.Background(), `INSERT INTO scheduled_runs (workspace_id, monitor_id, region, trigger, scheduled_at, status, attempts, claim_token, lease_expires_at)
			VALUES ($1, $2, 'syd', 'schedule', $3, 'running', 1, gen_random_uuid(), now() + interval '1 minute') RETURNING id, claim_token`, ref.WorkspaceID, m, at).Scan(&ref.ID, &ref.ClaimToken); err != nil {
			t.Fatal(err)
		}
		code := 503
		lat := 10
		out, err := s.engine.ProcessResult(context.Background(), ref, checker.Result{CheckedAt: at, Outcome: o, StatusCode: &code, LatencyMs: &lat, ErrorCategory: "http_status"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	step(domain.OutcomeDown)
	out := step(domain.OutcomeDown)
	if out.OpenedIncidentID == "" {
		t.Fatal("incident did not open")
	}
	var res struct {
		Result struct {
			DuringOngoingFailure bool `json:"during_ongoing_failure"`
		} `json:"result"`
	}
	if code := c.do("POST", "/api/w/acme/incidents/"+out.OpenedIncidentID+"/resolve", map[string]string{"note": "Fixed upstream"}, &res); code != 200 {
		t.Fatalf("resolve = %d", code)
	}
	if !res.Result.DuringOngoingFailure {
		t.Fatal("resolve should report the monitor was still failing")
	}
	if o := step(domain.OutcomeDown); o.OpenedIncidentID != "" {
		t.Fatal("new incident opened after one failure; threshold is 2 new failures")
	}
	if o := step(domain.OutcomeDown); o.OpenedIncidentID == "" {
		t.Fatal("new incident should open after 2 new consecutive failures")
	}
	if code := c.do("POST", "/api/w/acme/incidents/"+out.OpenedIncidentID+"/resolve", map[string]string{}, nil); code != 409 {
		t.Fatalf("resolving a resolved incident = %d, want 409", code)
	}
}

// TestPublicStatusPayloadFiltering checks that the public endpoint never
// carries internal notes, monitor URLs, error details or draft updates.
func TestPublicStatusPayloadFiltering(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	pool := s.acme.Pool
	m := s.acme.Monitor(t, "Checkout", testutil.MonitorOpts{URL: "https://internal-gw.acme.example/health"})
	var pageID, compID, incID string
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `INSERT INTO status_pages (workspace_id, slug, title, published_title, published_intro, published_at) VALUES ($1, 'acme', 'Acme', 'Acme status', '', now()) RETURNING id`, s.acme.WorkspaceID).Scan(&pageID))
	must(pool.QueryRow(ctx, `INSERT INTO public_components (status_page_id, workspace_id, service_id, display_name, draft_included, published, published_display_name, published_description, published_position)
		VALUES ($1, $2, $3, 'Checkout', true, true, 'Checkout', '', 0) RETURNING id`, pageID, s.acme.WorkspaceID, s.acme.ServiceID).Scan(&compID))
	must(pool.QueryRow(ctx, `INSERT INTO incidents (workspace_id, number, monitor_id, service_id, title, severity, opened_at) VALUES ($1, 1, $2, $3, 'internal title 503 from internal-gw', 'sev1', now()) RETURNING id`,
		s.acme.WorkspaceID, m, s.acme.ServiceID).Scan(&incID))
	_, err := pool.Exec(ctx, `INSERT INTO incident_events (incident_id, workspace_id, actor_type, type, body) VALUES ($1, $2, 'user', 'note', 'PRIVATE-NOTE db password rotated')`, incID, s.acme.WorkspaceID)
	must(err)
	var si string
	must(pool.QueryRow(ctx, `INSERT INTO status_incidents (status_page_id, workspace_id, incident_id, title, impact, component_ids, first_published_at) VALUES ($1, $2, $3, 'Checkout errors', 'major', ARRAY[$4::uuid], now()) RETURNING id`,
		pageID, s.acme.WorkspaceID, incID, compID).Scan(&si))
	_, err = pool.Exec(ctx, `INSERT INTO status_updates (status_incident_id, workspace_id, status, body, state, published_at) VALUES ($1, $2, 'investigating', 'We are investigating.', 'published', now()),
		($1, $2, 'identified', 'DRAFT-UPDATE not ready', 'draft', NULL)`, si, s.acme.WorkspaceID)
	must(err)
	// An unpublished component must not appear either.
	var svc2 string
	must(pool.QueryRow(ctx, `INSERT INTO services (workspace_id, name, slug) VALUES ($1, 'Secret Admin', 'secret-admin') RETURNING id`, s.acme.WorkspaceID).Scan(&svc2))
	_, err = pool.Exec(ctx, `INSERT INTO public_components (status_page_id, workspace_id, service_id, display_name, draft_included) VALUES ($1, $2, $3, 'Secret Admin', true)`, pageID, s.acme.WorkspaceID, svc2)
	must(err)

	resp, err := http.Get(s.srv.URL + "/api/public/status/acme")
	must(err)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("public status = %d %s", resp.StatusCode, raw)
	}
	for _, leak := range []string{"PRIVATE-NOTE", "DRAFT-UPDATE", "internal-gw", "internal title", m, incID, "Secret Admin", "workspace_id", "monitor"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("public payload leaks %q: %s", leak, raw)
		}
	}
	if !strings.Contains(string(raw), "We are investigating.") || !strings.Contains(string(raw), "Checkout errors") {
		t.Errorf("public payload missing published content: %s", raw)
	}
	if code := s.anon().do("GET", "/api/public/status/does-not-exist", nil, nil); code != 404 {
		t.Fatalf("unknown slug = %d, want 404", code)
	}
}

func TestStatusPagePublishRequiresOwnerAndConfirmation(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	var pageID string
	if err := s.acme.Pool.QueryRow(ctx, `INSERT INTO status_pages (workspace_id, slug, title) VALUES ($1, 'acme', 'Acme') RETURNING id`, s.acme.WorkspaceID).Scan(&pageID); err != nil {
		t.Fatal(err)
	}
	eng, owner := s.login("engineer@acme.test"), s.login("owner@acme.test")
	draft := map[string]any{"components": []map[string]any{{"service_id": s.acme.ServiceID, "included": true, "display_name": "Checkout", "position": 0}}}
	if code := eng.do("PATCH", "/api/w/acme/status-pages/"+pageID, draft, nil); code != 200 {
		t.Fatalf("engineer draft edit = %d", code)
	}
	if code := eng.do("POST", "/api/w/acme/status-pages/"+pageID+"/publish", map[string]bool{"confirm": true}, nil); code != 403 {
		t.Fatalf("engineer publish = %d, want 403", code)
	}
	if code := owner.do("POST", "/api/w/acme/status-pages/"+pageID+"/publish", map[string]bool{"confirm": false}, nil); code != 422 {
		t.Fatalf("publish without confirm = %d, want 422", code)
	}
	// Not public until published.
	if code := s.anon().do("GET", "/api/public/status/acme", nil, nil); code != 404 {
		t.Fatalf("unpublished page public = %d, want 404", code)
	}
	if code := owner.do("POST", "/api/w/acme/status-pages/"+pageID+"/publish", map[string]bool{"confirm": true}, nil); code != 200 {
		t.Fatalf("publish = %d", code)
	}
	var pub struct {
		Components []struct{ Name string } `json:"components"`
	}
	if code := s.anon().do("GET", "/api/public/status/acme", nil, &pub); code != 200 || len(pub.Components) != 1 {
		t.Fatalf("published page = %d %+v", code, pub)
	}
}

func TestLastOwnerCannotBeDemoted(t *testing.T) {
	s := newStack(t)
	owner := s.login("owner@acme.test")
	if code := owner.do("PATCH", "/api/w/acme/members/"+s.acme.Owner, map[string]string{"role": "viewer"}, nil); code != 409 {
		t.Fatalf("demote last owner = %d, want 409", code)
	}
	if code := owner.do("PATCH", "/api/w/acme/members/"+s.acme.Viewer, map[string]string{"role": "engineer"}, nil); code != 200 {
		t.Fatalf("promote viewer = %d", code)
	}
}
