// Package testutil provides integration-test fixtures backed by a real
// PostgreSQL server. Set TEST_DATABASE_URL to a database the test user may
// use as a maintenance connection (it needs CREATEDB); each test package gets
// its own freshly created database so packages can run in parallel.
// Without TEST_DATABASE_URL the integration tests are skipped.
package testutil

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"sentinel/internal/auth"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/secretbox"
)

var (
	once    sync.Once
	shared  *pgxpool.Pool
	initErr error
)

var nameRe = regexp.MustCompile(`[^a-z0-9_]`)

// DB returns a pool to a database dedicated to the calling package, created
// and migrated on first use. Call Reset between tests that need a clean slate.
func DB(t testing.TB, pkg string) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping integration test")
	}
	once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		name := "sentinel_it_" + nameRe.ReplaceAllString(strings.ToLower(pkg), "_")
		admin, err := db.Open(ctx, base)
		if err != nil {
			initErr = err
			return
		}
		defer admin.Close()
		_, _ = admin.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
		if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, name)); err != nil {
			initErr = err
			return
		}
		u, err := url.Parse(base)
		if err != nil {
			initErr = err
			return
		}
		u.Path = "/" + name
		shared, initErr = db.Open(ctx, u.String())
		if initErr == nil {
			_, initErr = db.Migrate(ctx, shared)
		}
	})
	if initErr != nil {
		t.Fatalf("test database: %v", initErr)
	}
	return shared
}

// Reset truncates every table (keeping the schema) so a test starts empty.
func Reset(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `DO $$ DECLARE r record; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations' LOOP
			EXECUTE 'TRUNCATE TABLE ' || quote_ident(r.tablename) || ' RESTART IDENTITY CASCADE';
		END LOOP; END $$`)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
}

// Redis starts an in-process miniredis server for the test.
func Redis(t testing.TB) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	return c, m
}

var testKey = []byte("0123456789abcdef0123456789abcdef")

func Box(t testing.TB) *secretbox.Box {
	b, err := secretbox.New(testKey)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const Password = "correct horse battery"

var (
	hashOnce sync.Once
	hash     string
)

// Fixture is a workspace with one user per role, one service and helpers.
type Fixture struct {
	Pool        *pgxpool.Pool
	WorkspaceID string
	Slug        string
	ServiceID   string
	Owner       string
	Engineer    string
	Viewer      string
}

func Workspace(t testing.TB, pool *pgxpool.Pool, slug string) Fixture {
	t.Helper()
	ctx := context.Background()
	hashOnce.Do(func() {
		var err error
		hash, err = auth.HashPassword(Password)
		if err != nil {
			panic(err)
		}
	})
	f := Fixture{Pool: pool, Slug: slug}
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (slug, name) VALUES ($1, $1) RETURNING id`, slug).Scan(&f.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		role string
		dst  *string
	}{{"owner", &f.Owner}, {"engineer", &f.Engineer}, {"viewer", &f.Viewer}} {
		email := fmt.Sprintf("%s@%s.test", r.role, slug)
		if err := pool.QueryRow(ctx, `INSERT INTO users (email, name, password_hash) VALUES ($1, $2, $3) RETURNING id`, email, strings.ToUpper(r.role[:1])+r.role[1:]+" "+slug, hash).Scan(r.dst); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO memberships (workspace_id, user_id, role) VALUES ($1, $2, $3)`, f.WorkspaceID, *r.dst, r.role); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.QueryRow(ctx, `INSERT INTO services (workspace_id, name, slug, tier) VALUES ($1, 'Checkout API', 'checkout-api', 1) RETURNING id`, f.WorkspaceID).Scan(&f.ServiceID); err != nil {
		t.Fatal(err)
	}
	return f
}

type MonitorOpts struct {
	URL               string
	Regions           []string
	Interval          int
	FailureThreshold  int
	RecoveryThreshold int
	Enabled           *bool
}

func (f Fixture) Monitor(t testing.TB, name string, o MonitorOpts) string {
	t.Helper()
	if o.URL == "" {
		o.URL = "https://example.com/health"
	}
	if len(o.Regions) == 0 {
		o.Regions = []string{"syd"}
	}
	if o.Interval == 0 {
		o.Interval = 30
	}
	if o.FailureThreshold == 0 {
		o.FailureThreshold = 3
	}
	if o.RecoveryThreshold == 0 {
		o.RecoveryThreshold = 2
	}
	enabled := true
	if o.Enabled != nil {
		enabled = *o.Enabled
	}
	ctx := context.Background()
	var id string
	if err := f.Pool.QueryRow(ctx, `INSERT INTO monitors (workspace_id, service_id, name, target_url, interval_seconds, timeout_ms,
		failure_threshold, recovery_threshold, regions, enabled, next_run_at) VALUES ($1, $2, $3, $4, $5, 2000, $6, $7, $8, $9, now()) RETURNING id`,
		f.WorkspaceID, f.ServiceID, name, o.URL, o.Interval, o.FailureThreshold, o.RecoveryThreshold, o.Regions, enabled).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Pool.Exec(ctx, `INSERT INTO monitor_state (monitor_id, workspace_id) VALUES ($1, $2)`, id, f.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	for _, r := range o.Regions {
		if _, err := f.Pool.Exec(ctx, `INSERT INTO monitor_region_state (monitor_id, region) VALUES ($1, $2)`, id, r); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// AlertRule creates a local-outbox channel and a rule for all incidents.
func (f Fixture) AlertRule(t testing.TB, box *secretbox.Box, cooldown int) (channelID, ruleID string) {
	t.Helper()
	ctx := context.Background()
	if err := f.Pool.QueryRow(ctx, `SELECT gen_random_uuid()`).Scan(&channelID); err != nil {
		t.Fatal(err)
	}
	enc, _ := box.Seal([]byte("oncall@"+f.Slug+".test"), []byte(channelID))
	if _, err := f.Pool.Exec(ctx, `INSERT INTO notification_channels (id, workspace_id, name, type, target_hint, secret_enc) VALUES ($1, $2, 'On-call', 'email', 'o•••', $3)`,
		channelID, f.WorkspaceID, enc); err != nil {
		t.Fatal(err)
	}
	if err := f.Pool.QueryRow(ctx, `INSERT INTO alert_rules (workspace_id, name, channel_id, min_severity, events, cooldown_seconds)
		VALUES ($1, 'All', $2, 'sev3', '{incident.opened,incident.acknowledged,incident.resolved}', $3) RETURNING id`, f.WorkspaceID, channelID, cooldown).Scan(&ruleID); err != nil {
		t.Fatal(err)
	}
	return
}

// Count runs a count(*) query.
func Count(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}
