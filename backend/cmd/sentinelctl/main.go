// Command sentinelctl is the operator CLI: migrations, demo seed/reset and
// demo target control.
//
//	sentinelctl migrate
//	sentinelctl seed              # create the demo workspace (fails if present)
//	sentinelctl reset --yes       # DROP all Sentinel data, migrate, seed (refused in production)
//	sentinelctl target <service> <healthy|slow|failing|timeout|flapping>
//	sentinelctl target reset
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
	_ "time/tzdata"

	"sentinel/internal/config"
	"sentinel/internal/platform/db"
	"sentinel/internal/platform/secretbox"
	"sentinel/internal/seed"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage: sentinelctl <command>
  migrate                       apply database migrations
  seed [--if-empty]             create the demo workspace (--if-empty: succeed if it exists)
  reset --yes                   drop all data, migrate and seed (not allowed in production)
  target <service> <mode>       set demo target mode (healthy|slow|failing|timeout|flapping)
  target reset                  set every demo service healthy
  probe <url>                   exit 0 if GET <url> answers 2xx within 3s (container health check)`)
	os.Exit(2)
}

func main() {
	// All times are handled and emitted in UTC regardless of the host zone.
	time.Local = time.UTC
	if len(os.Args) < 2 {
		usage()
	}
	if os.Args[1] == "probe" {
		// Container health check for images without a shell or curl.
		if len(os.Args) < 3 {
			usage()
		}
		probe(os.Args[2])
		return
	}
	cfg, err := config.Load()
	if err != nil {
		fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	switch os.Args[1] {
	case "migrate":
		pool, err := db.Open(ctx, cfg.DatabaseURL)
		if err != nil {
			fail(err)
		}
		applied, err := db.Migrate(ctx, pool)
		if err != nil {
			fail(err)
		}
		fmt.Printf("migrations applied: %v\n", applied)
	case "seed", "reset":
		if cfg.IsProduction() {
			fail(fmt.Errorf("refusing to %s demo data with APP_ENV=production", os.Args[1]))
		}
		if os.Args[1] == "reset" && (len(os.Args) < 3 || os.Args[2] != "--yes") {
			fail(fmt.Errorf("reset deletes every workspace, user and check in this database; re-run with --yes to confirm"))
		}
		pool, err := db.Open(ctx, cfg.DatabaseURL)
		if err != nil {
			fail(err)
		}
		box, err := secretbox.New(cfg.SecretsKey)
		if err != nil {
			fail(err)
		}
		opts := seed.Options{TargetBaseURL: env("SEED_TARGET_BASE_URL", "http://127.0.0.1:8090"), Password: env("SEED_PASSWORD", "sentinel-demo"),
			IntervalSeconds: envInt("SEED_INTERVAL_SECONDS", max(cfg.MinIntervalSeconds, 10))}
		start := time.Now()
		if os.Args[1] == "reset" {
			err = seed.Reset(ctx, pool, box, opts)
		} else {
			if _, err = db.Migrate(ctx, pool); err == nil {
				err = seed.Seed(ctx, pool, box, opts)
			}
		}
		if errors.Is(err, seed.ErrAlreadySeeded) && len(os.Args) > 2 && os.Args[2] == "--if-empty" {
			fmt.Println("demo workspace already present; nothing to do")
			return
		}
		if err != nil {
			fail(err)
		}
		fmt.Printf("demo workspace 'corella' seeded in %s (target %s, interval %ds)\n", time.Since(start).Round(time.Millisecond), opts.TargetBaseURL, opts.IntervalSeconds)
		fmt.Println("users: mei@corella.example (owner), liam@corella.example (engineer), priya@corella.example (viewer), noah@bilby.example (other tenant)")
	case "target":
		if len(os.Args) < 3 {
			usage()
		}
		if cfg.TargetControlURL == "" {
			fail(fmt.Errorf("TARGET_CONTROL_URL is not set"))
		}
		var req *http.Request
		if os.Args[2] == "reset" {
			req, _ = http.NewRequestWithContext(ctx, http.MethodPost, cfg.TargetControlURL+"/control/reset", nil)
		} else {
			if len(os.Args) < 4 {
				usage()
			}
			b, _ := json.Marshal(map[string]string{"service": os.Args[2], "mode": os.Args[3]})
			req, _ = http.NewRequestWithContext(ctx, http.MethodPost, cfg.TargetControlURL+"/control", bytes.NewReader(b))
		}
		req.Header.Set("Authorization", "Bearer "+cfg.TargetControlToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			fail(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		fmt.Println(string(body))
		if resp.StatusCode >= 400 {
			os.Exit(1)
		}
	default:
		usage()
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

func probe(url string) {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		fmt.Fprintln(os.Stderr, "status", resp.StatusCode)
		os.Exit(1)
	}
}
