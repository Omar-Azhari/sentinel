package config

import (
	"strings"
	"testing"
)

func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

var safeProduction = map[string]string{
	"APP_ENV":                      "production",
	"DEMO_MODE":                    "false",
	"DEV_TARGET_ALLOWLIST":         "",
	"COOKIE_SECURE":                "true",
	"SECRETS_KEY":                  "cHJvZHVjdGlvbi1rZXktdGhhdC1pcy0zMi1ieXRlcyE=",
	"METRICS_TOKEN":                "metrics-token",
	"MONITOR_MIN_INTERVAL_SECONDS": "30",
}

func TestSafeProductionConfigLoads(t *testing.T) {
	setEnv(t, safeProduction)
	c, err := Load()
	if err != nil {
		t.Fatalf("safe production config refused: %v", err)
	}
	if !c.IsProduction() || len(c.DevTargetAllowlist) != 0 {
		t.Fatalf("unexpected config %+v", c)
	}
}

func TestProductionRefusesUnsafeSettings(t *testing.T) {
	cases := map[string]struct {
		key, value, want string
	}{
		"demo mode":         {"DEMO_MODE", "true", "DEMO_MODE must be false"},
		"private target":    {"DEV_TARGET_ALLOWLIST", "127.0.0.1:8090", "DEV_TARGET_ALLOWLIST must be empty"},
		"insecure cookie":   {"COOKIE_SECURE", "false", "COOKIE_SECURE must be true"},
		"development key":   {"SECRETS_KEY", DevSecretsKey, "SECRETS_KEY must not be the development key"},
		"no metrics token":  {"METRICS_TOKEN", "", "METRICS_TOKEN must be set"},
		"fast check limits": {"MONITOR_MIN_INTERVAL_SECONDS", "10", "MONITOR_MIN_INTERVAL_SECONDS must be >= 30"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setEnv(t, safeProduction)
			t.Setenv(tc.key, tc.value)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestDevelopmentAllowsTheLocalTarget(t *testing.T) {
	setEnv(t, map[string]string{"APP_ENV": "development", "DEMO_MODE": "true", "DEV_TARGET_ALLOWLIST": "127.0.0.1:8090",
		"MONITOR_MIN_INTERVAL_SECONDS": "10", "SECRETS_KEY": DevSecretsKey})
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.DevTargetAllowlist) != 1 || c.DevTargetAllowlist[0] != "127.0.0.1:8090" {
		t.Fatalf("allowlist = %v", c.DevTargetAllowlist)
	}
}

func TestRejectsMalformedValues(t *testing.T) {
	for k, v := range map[string]string{"APP_ENV": "staging", "DEV_TARGET_ALLOWLIST": "no-port", "SECRETS_KEY": "c2hvcnQ="} {
		t.Run(k, func(t *testing.T) {
			setEnv(t, map[string]string{"APP_ENV": "development", "SECRETS_KEY": DevSecretsKey, "DEV_TARGET_ALLOWLIST": ""})
			t.Setenv(k, v)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q accepted", k, v)
			}
		})
	}
}
