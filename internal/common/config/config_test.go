package config_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// setEnv applies a map of LEADKART_* env vars for the duration of one
// test. t.Setenv reverts on completion + isolates per-test state.
func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

// minRequired sets the four mandatory env vars Validate enforces; any
// test whose subject isn't a missing-field path needs these set.
func minRequired() map[string]string {
	return map[string]string{
		"LEADKART_POSTGRES__DSN":    "postgres://leadkart_app:pw@localhost:5432/leadkart?sslmode=disable",
		"LEADKART_REDIS__ADDR":      "localhost:6379",
		"LEADKART_JWT__KEY_ID":      "k1",
		"LEADKART_JWT__SIGNING_KEY": validJWTKey,
	}
}

// arch-test:serial — uses t.Setenv (incompatible with t.Parallel)
func TestLoad_FileThenEnv(t *testing.T) {
	dir := t.TempDir()
	yamlFile := filepath.Join(dir, "leadkart.yaml")
	yaml := `
env: production
http:
  trusted_proxies: none
listen:
  api: ":7000"
otel:
  service_name: leadkart-from-file
  sample_ratio: 0.25
`
	writeFile(t, yamlFile, yaml)

	setEnv(t, minRequired())
	t.Setenv("LEADKART_CONFIG_FILE", yamlFile)
	t.Setenv("LEADKART_IDENTITY__LOCKOUT_KEY", "GuFuceASeYJI/9HY9E67i3iDbGag7KAH9bmR2CKvObQ=")
	t.Setenv("LEADKART_IDENTITY__MFA_KEYS", "k1:3q8wQ4Hn0p5Zb1xVfYcLr9sTt2uKjMa6dEgWiOoPhSk=")
	t.Setenv("LEADKART_PAGINATION__CURSOR_KEYS", "c1:xT7vLp2QnR9sKw4ZyA1Eb6Jd0HfGm3Ui5OcWnTqVhYo=")
	t.Setenv("LEADKART_LISTEN__API", ":7777") // env should win over file

	for k, v := range map[string]string{"ENDPOINT": "s3.example.in", "REGION": "ap-south-1", "BUCKET": "docs", "EXPORTS_BUCKET": "exports", "ACCESS_KEY_ID": "key", "SECRET_ACCESS_KEY": "secret-key", "USE_TLS": "true", "RETENTION_YEARS": "8"} {
		t.Setenv("LEADKART_OBJECT_STORE__"+k, v)
	}
	t.Setenv("LEADKART_DOCUMENTS__GOTENBERG_URL", "http://gotenberg:3000")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Env != "production" {
		t.Fatalf("file Env: got %q want production", cfg.Env)
	}
	if cfg.Listen.API != ":7777" {
		t.Fatalf("env beats file: got %q want :7777", cfg.Listen.API)
	}
	if cfg.OTel.ServiceName != "leadkart-from-file" {
		t.Fatalf("file OTel.ServiceName: got %q", cfg.OTel.ServiceName)
	}
	if cfg.OTel.SampleRatio != 0.25 {
		t.Fatalf("file OTel.SampleRatio: got %v want 0.25", cfg.OTel.SampleRatio)
	}
}

// arch-test:serial — uses t.Setenv (incompatible with t.Parallel)
func TestLoad_RejectsMissingPostgres(t *testing.T) {
	required := minRequired()
	delete(required, "LEADKART_POSTGRES__DSN")
	setEnv(t, required)
	_, err := config.Load()
	if !errors.Is(err, config.ErrMissingPostgres) {
		t.Fatalf("expected ErrMissingPostgres, got %v", err)
	}
}

// arch-test:serial — uses t.Setenv (incompatible with t.Parallel)
func TestLoad_RejectsBadConfigFile(t *testing.T) {
	setEnv(t, minRequired())
	t.Setenv("LEADKART_CONFIG_FILE", "/no/such/file.yaml")
	_, err := config.Load()
	if err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", path, err)
	}
}

// Owner ruling 2026-11-21 sets the session numbers: "a session unused for 24 hours ends" (idle timeout)
// and the absolute session length stays 14 days.
//
// arch-test:serial — uses t.Setenv (incompatible with t.Parallel)
func TestLoad_Defaults(t *testing.T) {
	setEnv(t, minRequired())
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen.API != ":8080" || cfg.Listen.Admin != ":9090" || cfg.OTel.ServiceName != "leadkart-api" {
		t.Fatalf("Listen = %+v, OTel.ServiceName = %q", cfg.Listen, cfg.OTel.ServiceName)
	}
	if cfg.Refresh.FamilyCap != 5 || cfg.Refresh.SlidingTTL != 24*time.Hour || cfg.Refresh.AbsoluteTTL != 14*24*time.Hour {
		t.Fatalf("Refresh = %+v, want family cap 5, sliding 24h, absolute 14 days", cfg.Refresh)
	}
	if cfg.HTTP.TrustedProxies != "" {
		t.Fatalf("TrustedProxies default %q, want empty (trust nobody)", cfg.HTTP.TrustedProxies)
	}
	want := config.RateLimitConfig{
		Login:              config.RouteLimit{PerMinute: 6, Burst: 12},
		Refresh:            config.RouteLimit{PerMinute: 30, Burst: 20},
		TenantRegistration: config.RouteLimit{PerMinute: 10, Burst: 5},
		ChangePassword:     config.RouteLimit{PerMinute: 5, Burst: 5},
		AdminPasswordReset: config.RouteLimit{PerMinute: 2, Burst: 20},
		EmailChange:        config.RouteLimit{PerMinute: 2, Burst: 20},
		CreateUser:         config.RouteLimit{PerMinute: 2, Burst: 20},
		UserActivation:     config.RouteLimit{PerMinute: 5, Burst: 40},
		CompanyChoice:      config.RouteLimit{PerMinute: 10, Burst: 10},
		Mfa:                config.RouteLimit{PerMinute: 6, Burst: 10},
		BulkImport:         config.RouteLimit{PerMinute: 30, Burst: 60},
		SharedDocument:     config.RouteLimit{PerMinute: 30, Burst: 10},
		CaptchaChallenge:   config.RouteLimit{PerMinute: 120, Burst: 60},
	}
	if cfg.RateLimit != want {
		t.Fatalf("RateLimit defaults = %+v, want %+v", cfg.RateLimit, want)
	}
	if cfg.Identity.TemporaryPasswordTTL != 24*time.Hour {
		t.Fatalf("Identity.TemporaryPasswordTTL default = %v, want 24h (ADR 0069 item 64)", cfg.Identity.TemporaryPasswordTTL)
	}
	if cfg.Argon2 != (config.Argon2Config{MaxConcurrent: 16, QueueTimeout: 2 * time.Second, MaxPerPerson: 1, ReservedAuthenticated: 4}) {
		t.Fatalf("Argon2 defaults = %+v", cfg.Argon2)
	}
}

// arch-test:serial — uses t.Setenv (incompatible with t.Parallel)
func TestLoad_EnvOverridesDefaults(t *testing.T) {
	setEnv(t, minRequired())
	t.Setenv("LEADKART_HTTP__TRUSTED_PROXIES", "10.0.0.0/8")
	t.Setenv("LEADKART_RATE_LIMIT__LOGIN__PER_MINUTE", "600")
	t.Setenv("LEADKART_RATE_LIMIT__LOGIN__BURST", "50")
	t.Setenv("LEADKART_RATE_LIMIT__REFRESH__PER_MINUTE", "120")
	t.Setenv("LEADKART_RATE_LIMIT__REFRESH__BURST", "40")
	t.Setenv("LEADKART_ARGON2__MAX_CONCURRENT", "8")
	t.Setenv("LEADKART_ARGON2__QUEUE_TIMEOUT", "500ms")
	t.Setenv("LEADKART_RATE_LIMIT__CHANGE_PASSWORD__PER_MINUTE", "2")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Argon2.MaxConcurrent != 8 || cfg.Argon2.QueueTimeout != 500*time.Millisecond {
		t.Fatalf("Argon2 = %+v", cfg.Argon2)
	}
	if got := cfg.RateLimit.ChangePassword; got.PerMinute != 2 || got.Burst != 5 {
		t.Fatalf("ChangePassword = %+v, want {2 5}", got)
	}
	if cfg.HTTP.TrustedProxies != "10.0.0.0/8" {
		t.Fatalf("TrustedProxies = %q", cfg.HTTP.TrustedProxies)
	}
	if got := cfg.RateLimit.Login; got.PerMinute != 600 || got.Burst != 50 {
		t.Fatalf("Login = %+v, want {600 50}", got)
	}
	if got := cfg.RateLimit.Refresh; got.PerMinute != 120 || got.Burst != 40 {
		t.Fatalf("Refresh = %+v, want {120 40}", got)
	}
	if cfg.RateLimit.TenantRegistration.PerMinute != 10 {
		t.Fatalf("an untouched route lost its default: %+v", cfg.RateLimit.TenantRegistration)
	}
}

// Round 2 item 11: a parsed keyring entry never prints its key, in any printer.
func TestMfaKey_RedactsInEveryPrinter(t *testing.T) {
	t.Parallel()
	key := config.MfaKey{ID: "k1", Key: bytes.Repeat([]byte{7}, 32)}
	for _, p := range identitytest.RedactionProblems(key, "k1", string(key.Key), fmt.Sprintf("%d", key.Key), hex.EncodeToString(key.Key), "7 7 7") {
		t.Error(p)
	}
	for _, p := range identitytest.RedactionProblems(&key, "k1", string(key.Key), fmt.Sprintf("%d", key.Key), hex.EncodeToString(key.Key), "7 7 7") {
		t.Error(p)
	}
}
