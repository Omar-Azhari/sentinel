// Package config loads process configuration from environment variables and
// refuses unsafe combinations (for example demo targets in production).
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// DevSecretsKey is the documented development key. Production refuses it.
const DevSecretsKey = "c2VudGluZWwtZGV2ZWxvcG1lbnQta2V5LTMyLWJ5dGU=" // "sentinel-development-key-32-byte"

type Config struct {
	Env      string // development | demo | production
	DemoMode bool

	HTTPAddr       string
	InternalAddr   string
	PublicURL      string
	AllowedOrigins []string
	CookieSecure   bool
	TrustProxy     bool
	Regions        []string

	DatabaseURL string
	RedisURL    string

	SecretsKey   []byte
	MetricsToken string

	// DevTargetAllowlist is an explicit list of host:port pairs that may be
	// private addresses (the local controlled target). Empty in production.
	DevTargetAllowlist      []string
	MinIntervalSeconds      int
	MaxMonitorsPerWorkspace int

	WorkerID          string
	WorkerRegion      string
	WorkerConcurrency int
	SchedulerEnabled  bool
	NotifierEnabled   bool
	RetentionEnabled  bool
	LeaseGrace        time.Duration
	MaxBacklog        int64

	RawRetentionDays int

	TargetControlURL   string
	TargetControlToken string

	// Live notification delivery is opt-in; the default writes to the local outbox.
	NotifyLiveDelivery bool
	SMTPAddr           string
	SMTPFrom           string
	WebhookSigningKey  string

	LogLevel string
}

func (c *Config) IsProduction() bool { return c.Env == "production" }

func Load() (*Config, error) {
	c := &Config{
		Env:                     env("APP_ENV", "development"),
		DemoMode:                envBool("DEMO_MODE", false),
		HTTPAddr:                env("HTTP_ADDR", ":8080"),
		InternalAddr:            env("INTERNAL_ADDR", ":9090"),
		PublicURL:               env("PUBLIC_URL", "http://localhost:5173"),
		AllowedOrigins:          envList("ALLOWED_ORIGINS", "http://localhost:5173,http://127.0.0.1:5173,http://localhost:8080"),
		CookieSecure:            envBool("COOKIE_SECURE", false),
		TrustProxy:              envBool("TRUST_PROXY_HEADERS", false),
		Regions:                 envList("REGIONS", "syd,sin"),
		DatabaseURL:             env("DATABASE_URL", "postgres://sentinel:sentinel@localhost:5432/sentinel?sslmode=disable"),
		RedisURL:                env("REDIS_URL", "redis://localhost:6379/0"),
		MetricsToken:            env("METRICS_TOKEN", ""),
		DevTargetAllowlist:      envList("DEV_TARGET_ALLOWLIST", ""),
		MinIntervalSeconds:      envInt("MONITOR_MIN_INTERVAL_SECONDS", 30),
		MaxMonitorsPerWorkspace: envInt("MAX_MONITORS_PER_WORKSPACE", 100),
		WorkerID:                env("WORKER_ID", hostname()),
		WorkerRegion:            env("WORKER_REGION", "syd"),
		WorkerConcurrency:       envInt("WORKER_CONCURRENCY", 16),
		SchedulerEnabled:        envBool("SCHEDULER_ENABLED", true),
		NotifierEnabled:         envBool("NOTIFIER_ENABLED", true),
		RetentionEnabled:        envBool("RETENTION_ENABLED", true),
		LeaseGrace:              time.Duration(envInt("LEASE_GRACE_MS", 5000)) * time.Millisecond,
		MaxBacklog:              int64(envInt("MAX_QUEUE_BACKLOG", 5000)),
		RawRetentionDays:        envInt("RAW_RETENTION_DAYS", 14),
		TargetControlURL:        env("TARGET_CONTROL_URL", ""),
		TargetControlToken:      env("TARGET_CONTROL_TOKEN", ""),
		NotifyLiveDelivery:      envBool("NOTIFY_LIVE_DELIVERY", false),
		SMTPAddr:                env("SMTP_ADDR", ""),
		SMTPFrom:                env("SMTP_FROM", "sentinel@localhost"),
		WebhookSigningKey:       env("WEBHOOK_SIGNING_KEY", ""),
		LogLevel:                env("LOG_LEVEL", "info"),
	}

	keyB64 := env("SECRETS_KEY", DevSecretsKey)
	key, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil || len(key) != 32 {
		return nil, errors.New("SECRETS_KEY must be base64 for exactly 32 bytes")
	}
	c.SecretsKey = key

	if err := c.validate(keyB64); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate(keyB64 string) error {
	switch c.Env {
	case "development", "demo", "production", "test":
	default:
		return fmt.Errorf("APP_ENV must be development, demo, test or production, got %q", c.Env)
	}
	for _, hp := range c.DevTargetAllowlist {
		if _, _, err := net.SplitHostPort(hp); err != nil {
			return fmt.Errorf("DEV_TARGET_ALLOWLIST entry %q must be host:port", hp)
		}
	}
	if c.MinIntervalSeconds < 5 {
		return errors.New("MONITOR_MIN_INTERVAL_SECONDS must be >= 5")
	}
	if c.RawRetentionDays < 8 {
		return errors.New("RAW_RETENTION_DAYS must be >= 8 so 7-day dashboards use raw data")
	}
	if c.WorkerConcurrency < 1 || c.WorkerConcurrency > 256 {
		return errors.New("WORKER_CONCURRENCY must be between 1 and 256")
	}
	if c.IsProduction() {
		var problems []string
		if c.DemoMode {
			problems = append(problems, "DEMO_MODE must be false")
		}
		if len(c.DevTargetAllowlist) > 0 {
			problems = append(problems, "DEV_TARGET_ALLOWLIST must be empty (private targets are never allowed in production)")
		}
		if !c.CookieSecure {
			problems = append(problems, "COOKIE_SECURE must be true")
		}
		if keyB64 == DevSecretsKey {
			problems = append(problems, "SECRETS_KEY must not be the development key")
		}
		if c.MetricsToken == "" {
			problems = append(problems, "METRICS_TOKEN must be set")
		}
		if c.MinIntervalSeconds < 30 {
			problems = append(problems, "MONITOR_MIN_INTERVAL_SECONDS must be >= 30")
		}
		if len(problems) > 0 {
			return fmt.Errorf("unsafe production configuration: %s", strings.Join(problems, "; "))
		}
	}
	return nil
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	v, ok := os.LookupEnv(k)
	if !ok || v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(k string, def int) int {
	v, ok := os.LookupEnv(k)
	if !ok || v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envList(k, def string) []string {
	raw := env(k, def)
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "worker-local"
	}
	return h
}
