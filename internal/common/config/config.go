// Package config holds the strongly-typed [AppConfig] + the koanf-backed
// loader. Per ADR 0017: koanf v2 (Kailash Nadh) — composable env + file
// providers, no global state, generics-ready.
//
// Config flow:
//
//	Defaults → optional file (YAML) → env vars (LEADKART_*) → validation
//
// Env vars use the prefix `LEADKART_` and a `__` (double-underscore)
// nesting separator. e.g. `LEADKART_POSTGRES__DSN` → `Postgres.DSN`.
//
// File path is read from `LEADKART_CONFIG_FILE` (optional). Production
// typically passes a YAML; tests pass nothing and let env override.
//
// Citations: koanf README + Plausible Analytics + Brave Browser Go
// services + FerretDB use koanf v2 in production.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	envprovider "github.com/knadh/koanf/providers/env/v2"
	fileprovider "github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// EnvPrefix is the env-var namespace LeadKart claims. Values without
// this prefix are ignored.
const EnvPrefix = "LEADKART_"

// EnvSeparator is the nesting separator inside env-var keys.
// `LEADKART_POSTGRES__DSN` → `Postgres.DSN`.
const EnvSeparator = "__"

// configFileEnvVar names the optional YAML file that supplies defaults
// + non-secret values; secrets always come from env.
const configFileEnvVar = "LEADKART_CONFIG_FILE"

// AppConfig is the strongly-typed runtime configuration.
//
// Field tags drive koanf binding (`koanf:"…"`) + secrets-validator
// behaviour (`secret:"…"`). The validator inspects `secret` tag values
// to apply byte-length floors + placeholder rejection per [security.md]
// "Secrets integrity — startup validator".
type AppConfig struct {
	Env      string         `koanf:"env"` // EnvDevelopment | EnvTest | EnvStaging | EnvProduction, exactly
	Listen   ListenConfig   `koanf:"listen"`
	Postgres PostgresConfig `koanf:"postgres"`
	Redis    RedisConfig    `koanf:"redis"`
	JWT      JWTConfig      `koanf:"jwt"`
	Refresh  RefreshConfig  `koanf:"refresh"`
	OTel     OTelConfig     `koanf:"otel"`

	HTTP       HTTPConfig       `koanf:"http"`
	RateLimit  RateLimitConfig  `koanf:"rate_limit"`
	Argon2     Argon2Config     `koanf:"argon2"`
	Identity   IdentityConfig   `koanf:"identity"`
	Pagination PaginationConfig `koanf:"pagination"`

	ObjectStore ObjectStoreConfig `koanf:"object_store"`
	Documents   DocumentsConfig   `koanf:"documents"`
}

// IdentityConfig holds the Identity module's own secrets.
type IdentityConfig struct {
	// LockoutKey keys the failed-login counter of addresses with no usable account
	// (the phantom lockout, ADR 0068 D12): the table stores HMAC(key, email), never an
	// email. A dedicated secret, base64 (or hex) of at least 32 random bytes, so that
	// routine JWT signing-key rotation cannot reset every phantom counter while real
	// accounts stay locked (a short 423-vs-401 oracle after each rotation). REQUIRED
	// when Env is "production"; elsewhere an empty value falls back to a key derived
	// from the JWT signing key, with a boot WARN. Rotating it restarts the phantom
	// counters (they live 15 minutes) and has the same short oracle window, so rotate
	// it deliberately, not routinely. Generate with `openssl rand -base64 32`.
	LockoutKey string `koanf:"lockout_key" secret:"strong"`

	// TemporaryPasswordTTL is how long an admin's temporary password signs in (ADR 0078,
	// review ACR-C2): after it, sign-in answers temporary_password_expired and the admin
	// resets again. Default 24h, at most 7 days (pending owner sign-off, ADR 0069 item 64).
	TemporaryPasswordTTL time.Duration `koanf:"temporary_password_ttl"`

	// MfaKeys is the MFA keyring (production lane, spec call 8): "<id>:<base64 of 32 random bytes>", comma
	// separated, the first in front. The front key seals new TOTP secrets (AES-256-GCM) and MACs new
	// recovery codes; every key opens and verifies what it made, so a rotation puts a new key in front and
	// keeps the old one until nothing it made is live. REQUIRED in production. Generate a key with
	// `openssl rand -base64 32`.
	MfaKeys string `koanf:"mfa_keys" secret:"strong"`

	// StaffMfa is "optional" (the default in every environment, owner 2026-12-20: email and password; only
	// the enrolled are asked for a code) or "required" (opt-in: every staff member signs in with a second
	// factor, enrolling at sign-in if they have none).
	StaffMfa string `koanf:"staff_mfa"`

	// SignInCaptcha is "off" (the default in every environment until the web has the widget) or
	// "required": every sign-in carries a solved proof-of-work captcha (ADR 0093).
	SignInCaptcha string `koanf:"sign_in_captcha"`

	// CaptchaKey signs the captcha challenges. At least 32 characters, its own secret; needed
	// when SignInCaptcha is "required". With a key set the challenge route answers in either mode.
	// Generate with `openssl rand -base64 32`.
	CaptchaKey string `koanf:"captcha_key" secret:"strong"`
}

// Sign-in captcha modes ([IdentityConfig.SignInCaptcha]).
const (
	CaptchaOff      = "off"
	CaptchaRequired = "required"
)

// Staff MFA modes ([IdentityConfig.StaffMfa]).
const (
	StaffMfaRequired = "required"
	StaffMfaOptional = "optional"
)

// RingKey is one parsed entry of a keyring setting ([IdentityConfig.MfaKeys], [PaginationConfig.CursorKeys]).
type RingKey struct {
	ID  string
	Key []byte
}

// MfaKey is one parsed entry of [IdentityConfig.MfaKeys].
type MfaKey = RingKey

// String names the keyring entry, never its key (round 2 item 11).
func (k RingKey) String() string { return fmt.Sprintf("config.RingKey{id:%s key:[REDACTED]}", k.ID) }

// GoString is [RingKey.String].
func (k RingKey) GoString() string { return k.String() }

// Format prints [RingKey.String] for every verb.
func (k RingKey) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, k.String()) }

// MarshalText is [RingKey.String]: a JSON log line never carries the key.
func (k RingKey) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// ringKeyID is a keyring id: short, lower case, stored with every secret and code it made.
var ringKeyID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// MfaKeyring parses MfaKeys, the front key first. Empty is nil, nil.
func (i IdentityConfig) MfaKeyring() ([]MfaKey, error) {
	return parseKeyring("Identity.MfaKeys", i.MfaKeys)
}

// CursorKeyring parses CursorKeys, the front key first. Empty is nil, nil.
func (p PaginationConfig) CursorKeyring() ([]RingKey, error) {
	return parseKeyring("Pagination.CursorKeys", p.CursorKeys)
}

// parseKeyring reads "<id>:<base64 of 32 random bytes>" entries, comma separated, the front key first.
func parseKeyring(field, setting string) ([]RingKey, error) {
	raw := strings.TrimSpace(setting)
	if raw == "" {
		return nil, nil
	}
	var out []RingKey
	seen := map[string]bool{}
	for entry := range strings.SplitSeq(raw, ",") {
		id, enc, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok || !ringKeyID.MatchString(id) || seen[id] {
			return nil, fmt.Errorf("config: %s entries are <id>:<base64>, each id unique, lower case, at most 32 characters", field)
		}
		if isPlaceholder(enc) {
			return nil, fmt.Errorf("%w: %s key %q", ErrPlaceholderSecret, field, id)
		}
		key, ok := decodeBase64Any(enc)
		if !ok || len(key) != 32 {
			return nil, fmt.Errorf("config: %s key %q must be base64 of exactly 32 bytes (openssl rand -base64 32)", field, id)
		}
		if h := shannonEntropyBits(string(key)); h < minStrongEntropyBits {
			return nil, fmt.Errorf("config: %s key %q entropy too low: %.1f bits < %.0f bits floor", field, id, h, minStrongEntropyBits)
		}
		seen[id] = true
		out = append(out, RingKey{ID: id, Key: key})
	}
	return out, nil
}

// PaginationConfig holds the list cursors' secret.
type PaginationConfig struct {
	// CursorKeys is the cursor keyring (ADR 0089 §3): "<id>:<base64 of 32 random bytes>", comma
	// separated, the first in front. The front key seals every list cursor (AES-256-GCM); every key
	// opens, so a rotation puts a new key in front and keeps the old one for the lifetime of a cursor
	// (a client restarts a list once a cursor stops opening). REQUIRED in staging and production;
	// development and test fall back to a random key of the process. Generate with
	// `openssl rand -base64 32`.
	CursorKeys string `koanf:"cursor_keys" secret:"strong"`
}

// MaxTemporaryPasswordTTL bounds [IdentityConfig.TemporaryPasswordTTL]: longer is a
// standing credential, not a recovery.
const MaxTemporaryPasswordTTL = 7 * 24 * time.Hour

// LockoutKeyBytes decodes LockoutKey (standard or URL base64, padded or not; a hex
// string decodes as base64 too). Empty returns nil, nil: the caller falls back.
func (i IdentityConfig) LockoutKeyBytes() ([]byte, error) {
	s := strings.TrimSpace(i.LockoutKey)
	if s == "" {
		return nil, nil
	}
	if b, ok := decodeBase64Any(s); ok {
		return b, nil
	}
	return nil, errors.New("config: Identity.LockoutKey is not base64 (generate one with `openssl rand -base64 32`)")
}

// decodeBase64Any decodes s as standard or URL base64, padded or not.
func decodeBase64Any(s string) ([]byte, bool) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, true
		}
	}
	return nil, false
}

// ListenConfig holds network bind addresses for the API + admin
// (pprof + metrics) listeners + the cmd/worker admin probe listener.
// Admin is a separate port so probes + diagnostics don't share the
// public listener (per [observability] doctrine — pprof never on the
// public port). WorkerAdmin is the cmd/worker process's equivalent —
// the worker exposes no public API, only its admin probes.
type ListenConfig struct {
	API         string `koanf:"api"`          // ":8080"
	Admin       string `koanf:"admin"`        // ":9090"
	WorkerAdmin string `koanf:"worker_admin"` // ":9091"
}

// PostgresConfig carries the leadkart_app role DSN. Migrations run as
// the owner role through cmd/migrate, not via this DSN.
type PostgresConfig struct {
	DSN string `koanf:"dsn" secret:"connection_string"`
}

// RedisConfig — go-redis/v9 connection. Required: the HybridCache L2 and
// the short-lived claim keys share this client (ADR 0015).
type RedisConfig struct {
	Addr     string `koanf:"addr"`                   // "localhost:6379"
	Password string `koanf:"password" secret:"weak"` // optional
	DB       int    `koanf:"db"`                     // 0-15
}

// JWTConfig — HS256 signing key + kid header per [security.md] "JWT
// signing key + key history". Production rotates by populating
// `PreviousKeys` for the access-token-lifetime × 2 grace window.
type JWTConfig struct {
	KeyID        string               `koanf:"key_id"`
	SigningKey   string               `koanf:"signing_key" secret:"strong"`
	PreviousKeys []PreviousSigningKey `koanf:"previous_keys"`
}

// PreviousSigningKey carries one rotated-out key during the validation
// grace window. After grace expiry, remove from config.
type PreviousSigningKey struct {
	KeyID      string `koanf:"key_id"`
	SigningKey string `koanf:"signing_key" secret:"strong"`
}

// MaxRefreshGraceWindow caps Refresh.GraceWindow: the window in which a client
// that lost the response to a rotation may present the same token again. A
// replay is bound to the client that rotated (ADR 0068 D10) but a longer window is
// still a longer exposure for that client's own token; 2 minutes covers a slow
// mobile retry. 0 (strict rotation) stays valid.
const MaxRefreshGraceWindow = 120 * time.Second

// MaxRefreshAbsoluteTTL caps Refresh.AbsoluteTTL: a longer session is a longer
// life for a stolen refresh token.
const MaxRefreshAbsoluteTTL = 14 * 24 * time.Hour

// RefreshConfig — refresh-token lifetimes.
//
//   - AbsoluteTTL (default and maximum 14d, LEADKART_REFRESH__ABSOLUTE_TTL): a session ends this
//     long after the login that opened its family, however often it was rotated
//     (enforced in Family.RotateWithGrace from the family's signed_in_at; a refresh
//     past it answers 401 refresh_rejected with reason session_expired and the
//     family is revoked with reason absolute_ttl). It is also the lifetime of each
//     refresh token, clamped to that deadline.
//   - SlidingTTL (default 24h, LEADKART_REFRESH__SLIDING_TTL): the IDLE timeout. Each
//     refresh token lives SlidingTTL from its issue (min(issued + SlidingTTL, family
//     created + AbsoluteTTL)); a rotation renews it, a grace replay does not. A
//     session not refreshed for that long answers 401 refresh_rejected with reason
//     session_expired and the family is revoked with reason idle_timeout. Validated:
//     positive, shorter than AbsoluteTTL, longer than GraceWindow. The 24h default is
//     the owner's ruling of 2026-11-21 ("a session unused for 24 hours ends"; it was 2h).
//   - GraceWindow (default 30s, LEADKART_REFRESH__GRACE_WINDOW, 0 = strict
//     rotation, at most [MaxRefreshGraceWindow]): ADR 0068 D10.
type RefreshConfig struct {
	AbsoluteTTL time.Duration `koanf:"absolute_ttl"`
	SlidingTTL  time.Duration `koanf:"sliding_ttl"`
	GraceWindow time.Duration `koanf:"grace_window"`
	FamilyCap   int           `koanf:"family_cap"`
}

// OTelConfig — OpenTelemetry exporter + service identity. Honors
// [OTEL_EXPORTER_OTLP_ENDPOINT] when present.
type OTelConfig struct {
	ServiceName    string  `koanf:"service_name"`
	ServiceVersion string  `koanf:"service_version"`
	OTLPEndpoint   string  `koanf:"otlp_endpoint"`
	SampleRatio    float64 `koanf:"sample_ratio"` // 0.0 to 1.0
}

// HTTPConfig — public listener behaviour.
//
// TrustedProxies is a comma-separated list of CIDRs / bare IPs of the reverse
// proxies (the web BFF, an ingress) whose X-Forwarded-For is believed (ADR
// 0030 / 0068 D11). Only a request whose TCP peer is in the list has its
// X-Forwarded-For read, rightmost-untrusted hop first. Empty (the default)
// trusts nobody: every client is its socket address, so behind a BFF all
// clients then share one rate-limit bucket. A /0 range is refused.
type HTTPConfig struct {
	TrustedProxies string `koanf:"trusted_proxies"`
}

// RouteLimit is one token bucket: PerMinute is the steady refill rate, Burst the
// bucket size. Both must be positive.
type RouteLimit struct {
	PerMinute float64 `koanf:"per_minute"`
	Burst     int     `koanf:"burst"`
}

// RateLimitConfig — the limits of the anonymous credential routes (ADR 0068 D11). In-memory per
// process: with N replicas the effective limit is N times the setting.
//
// The credential routes are limited PER PERSON, from every network address together,
// and no per-address limiter counts them, the global one included (owner decision
// 2026-11-29, ADR 0068 D11 addendum 2): sign-in by a keyed stand-in of the email's
// canonical form (the trimmed, lowercased input when it is not an address), refresh by
// the session its token belongs to. Tenant registration stays per client address.
type RateLimitConfig struct {
	// Login is the per-person bucket of POST /api/v1/auth/login. Its burst is at least
	// [MinLoginBurst], so a person's wrong passwords reach the account lockout's 423
	// before any 429, and it refills within [LoginLockoutDuration].
	Login RouteLimit `koanf:"login"`
	// Refresh is the per-session bucket of POST /api/v1/auth/refresh (keyed by the
	// person whose refresh-token family the presented token belongs to: one device at
	// a time, so that is the session, and the keys are bounded by the people).
	Refresh            RouteLimit `koanf:"refresh"`
	TenantRegistration RouteLimit `koanf:"tenant_registration"` // POST /api/v1/tenants, per client

	// AdminPasswordReset is the per-ACTING-person budget of the admin password resets
	// (POST /api/v1/users/{userId}/password-resets and the platform twin, ADR 0078):
	// every reset hands out a working credential, so one admin cannot sweep a company.
	AdminPasswordReset RouteLimit `koanf:"admin_password_reset"`

	// EmailChange is the per-ACTING-person budget of the email changes (a member's
	// POST /api/v1/email-change-requests, an admin's PUT /api/v1/users/{userId}/email and
	// the platform twin, ADR 0078): their 409 email_taken says an address is someone's
	// sign-in, so it is never an unlimited oracle (review ACR-I1).
	EmailChange RouteLimit `koanf:"email_change"`

	// CreateUser is the per-ACTING-person budget of POST /api/v1/users (re-review 2 OOS-C):
	// its user_already_member says whether an address is a member of the company, so adding
	// members is never an unlimited oracle.
	CreateUser RouteLimit `koanf:"create_user"`

	// UserActivation is the per-ACTING-person budget of POST /api/v1/users/activations (ADR 0079):
	// every call hands out up to 50 working credentials, so one admin cannot sweep a company
	// faster than the budget allows. One call is one attempt, however many members it activates.
	UserActivation RouteLimit `koanf:"user_activation"`

	// CompanyChoice is the per-PERSON budget of the company choice and the company switch (ADR
	// 0079): POST /api/v1/auth/login/companies and /login/company each spend one attempt of the
	// person the verified company-choice token names (an unverifiable token is refused before any
	// budget), and POST /api/v1/auth/company-switches one of the signed-in person (on top of the
	// global limiter, which keys it by member).
	CompanyChoice RouteLimit `koanf:"company_choice"`

	// Mfa is the per-PERSON budget of the second-factor routes (the sign-in code, the enrolment
	// confirmation, the step-up and the account page's factor writes): six codes a minute, a burst of ten,
	// well inside the sign-in lockout's ten wrong tries. Unlike the limits above it is not in process: it
	// is kept per person in identity.mfa_attempt_budgets, so every replica spends one budget.
	Mfa RouteLimit `koanf:"mfa"`

	// BulkImport is the per-COMPANY budget of every bulk import route together (dry runs and commits,
	// every kind; POST /api/v1/users/bulk first): one call is one chunk of up to 500 rows. The
	// default allows a 10,000-row file, which is 20 dry-run and 20 commit chunks, plus re-checks.
	BulkImport RouteLimit `koanf:"bulk_import"`

	// SharedDocument is the per-client budget of GET /api/v1/shared-documents/{token}, the one
	// document read that needs no sign-in (ADR 0091).
	SharedDocument RouteLimit `koanf:"shared_document"`

	// CaptchaChallenge is the per-client budget of GET /api/v1/auth/login/challenges. A whole
	// office signs in from one address, so the burst covers it.
	CaptchaChallenge RouteLimit `koanf:"captcha_challenge"`

	// ChangePassword is the per-PERSON budget of current-password checks on
	// POST /api/v1/auth/change-password (a signed-in route, so keyed by the
	// person, not the client address).
	ChangePassword RouteLimit `koanf:"change_password"`
}

// ObjectStoreConfig is the S3-compatible bucket that holds uploaded letterhead images and
// rendered documents (ADR 0091). Objects are written once; in production the bucket has Object
// Lock in compliance mode for at least RetentionYears, which the start-up checks. Every field is
// required in staging and production; elsewhere an empty Endpoint means no object store.
// ExportsBucket is a second bucket, without Object Lock and with a one-day lifecycle: it holds export
// files (ADR 0094).
type ObjectStoreConfig struct {
	Endpoint        string `koanf:"endpoint"` // host[:port], no scheme
	Region          string `koanf:"region"`
	Bucket          string `koanf:"bucket"`
	ExportsBucket   string `koanf:"exports_bucket"`
	AccessKeyID     string `koanf:"access_key_id"`
	SecretAccessKey string `koanf:"secret_access_key" secret:"strong"`
	UseTLS          bool   `koanf:"use_tls"`
	RetentionYears  int    `koanf:"retention_years"`
}

// DocumentsConfig is the document renderer and the share links (ADR 0091).
type DocumentsConfig struct {
	// GotenbergURL is the base URL of the renderer on the internal network.
	GotenbergURL         string        `koanf:"gotenberg_url"`
	RenderTimeout        time.Duration `koanf:"render_timeout"`
	ShareLinkDefaultDays int           `koanf:"share_link_default_days"`
}

// Argon2Config bounds concurrent password hashing and verification in this
// process (ADR 0068 D12). Each Argon2id operation holds ~19 MiB for its whole
// duration, so the API container's 1 GiB limit is reached by roughly fifty
// simultaneous logins; MaxConcurrent slots keep the worst case at
// MaxConcurrent x ~19.5 MiB. A request that cannot get a slot within
// QueueTimeout answers 503 + Retry-After.
//
// Two more bounds keep one source from starving everyone: MaxPerPerson caps the
// password checks one PERSON has running at once (a sign-in is keyed by its canonical
// email, unknown addresses alike; owner decision 2026-11-29: nothing is bounded per
// network address, so an office behind one address shares only the process-wide
// pool); their further checks wait their turn in a line of argon2.DefaultMaxWaiting
// places within QueueTimeout, and a full line is refused with the same 503;
// ReservedAuthenticated keeps that many slots for signed-in work (change-password,
// create user, a reset confirmation with a valid token), so anonymous login and
// registration can use at most MaxConcurrent - ReservedAuthenticated.
type Argon2Config struct {
	MaxConcurrent         int           `koanf:"max_concurrent"`
	QueueTimeout          time.Duration `koanf:"queue_timeout"`
	MaxPerPerson          int           `koanf:"max_per_person"`
	ReservedAuthenticated int           `koanf:"reserved_authenticated"`
}

// Defaults returns the baseline AppConfig with safe non-production
// values. Loader merges this first, then file, then env; env wins.
func Defaults() AppConfig {
	return AppConfig{
		Env: EnvDevelopment,
		Listen: ListenConfig{
			API:         ":8080",
			Admin:       ":9090",
			WorkerAdmin: ":9091",
		},
		Refresh: RefreshConfig{
			AbsoluteTTL: MaxRefreshAbsoluteTTL,
			SlidingTTL:  24 * time.Hour,
			GraceWindow: 30 * time.Second,
			FamilyCap:   5,
		},
		OTel: OTelConfig{
			ServiceName:    "leadkart-api",
			ServiceVersion: "dev",
			SampleRatio:    1.0,
		},
		// Sizing (ADR 0068 D11 addendum 2): every number is per person (or per session),
		// so an office of any size behind one address meets none of them. One person: 12
		// tries in a row reach the 10-failure lockout (423) first, and 6 a minute refill
		// the bucket in 2 minutes, well inside the 15-minute lock. A session refreshes
		// once per 10-minute access token; 20 at once covers a browser waking every open
		// tab (each a grace replay of the same token) with room for retries.
		//
		// Owner decision 5 (2026-12-08, ADR 0079 "Rate limits"): normal use never meets a 429; a
		// budget only bites brute force or a sweep. An admin resets 20 passwords in a row, then 2 a
		// minute (go-live morning: a whole team forgetting its temporary passwords). A person or
		// an admin changes 20 emails in a row, then 2 a minute (fixing the addresses of an import).
		// An admin adds 20 members in a row, then 2 a minute (each is a form filled in; re-review 2
		// OOS-C). An admin activates 40 calls of 50 switched-off members in a row (2,000 people:
		// "Activate all" over every page of a large import), then 5 calls a minute. A person lists
		// or makes a company choice 10 times in a row, then 10 a minute (a choice follows a verified
		// password; one sign-in or switch spends one or two).
		RateLimit: RateLimitConfig{
			Login:              RouteLimit{PerMinute: 6, Burst: MinLoginBurst},
			Refresh:            RouteLimit{PerMinute: 30, Burst: 20},
			TenantRegistration: RouteLimit{PerMinute: 10, Burst: 5},
			ChangePassword:     RouteLimit{PerMinute: 5, Burst: 5},
			AdminPasswordReset: RouteLimit{PerMinute: 2, Burst: 20},
			EmailChange:        RouteLimit{PerMinute: 2, Burst: 20},
			CreateUser:         RouteLimit{PerMinute: 2, Burst: 20},
			UserActivation:     RouteLimit{PerMinute: 5, Burst: 40},
			CompanyChoice:      RouteLimit{PerMinute: 10, Burst: 10},
			Mfa:                RouteLimit{PerMinute: 6, Burst: 10},
			BulkImport:         RouteLimit{PerMinute: 30, Burst: 60},
			SharedDocument:     RouteLimit{PerMinute: 30, Burst: 10},
			CaptchaChallenge:   RouteLimit{PerMinute: 120, Burst: 60},
		},
		Identity: IdentityConfig{TemporaryPasswordTTL: 24 * time.Hour, StaffMfa: StaffMfaOptional, SignInCaptcha: CaptchaOff},
		// 16 slots x ~19.5 MiB = ~312 MiB of live Argon2 memory (the Go collector needs
		// headroom on top of it, which is why production sets GOMEMLIMIT, see
		// docker/compose.prod.yml); at ~30-50 ms an operation that is ~300-500
		// verifications a second per core budget. 1 check per person at once (8 more may wait);
		// 4 of the 16 slots are kept for signed-in work, so anonymous sign-in has 12: forty
		// people signing in at the same instant behind one address finish in about four
		// rounds of 30-50 ms, far inside the 2 s queue (TestHTTP_Login_FortyAtOnceFromOneAddress).
		Argon2:    Argon2Config{MaxConcurrent: 16, QueueTimeout: 2 * time.Second, MaxPerPerson: 1, ReservedAuthenticated: 4},
		Documents: DocumentsConfig{RenderTimeout: 20 * time.Second, ShareLinkDefaultDays: 7},
	}
}

// Load builds an [AppConfig] from defaults + optional YAML file + env.
//
// Returns the parsed config + a non-nil error if any provider failed
// to load OR if [Validate] rejects the merged result.
func Load() (AppConfig, error) { return load(Validate) }

// LoadWorker is [Load] for the worker binary: the same sources, validated with
// [ValidateWorker] (it has no HTTP listener, no rate limits, no password work and
// no phantom lockout key, so a production worker without a trusted-proxy decision
// boots).
func LoadWorker() (AppConfig, error) { return load(ValidateWorker) }

func load(validate func(AppConfig) error) (AppConfig, error) {
	k := koanf.New(".")

	cfg := Defaults()
	if err := k.Load(structProvider(cfg), nil); err != nil {
		return AppConfig{}, fmt.Errorf("config: load defaults: %w", err)
	}

	if path := os.Getenv(configFileEnvVar); path != "" {
		if err := k.Load(fileprovider.Provider(path), yaml.Parser()); err != nil {
			return AppConfig{}, fmt.Errorf("config: load %q: %w", path, err)
		}
	}

	envOpts := envprovider.Opt{
		Prefix: EnvPrefix,
		// `LEADKART_POSTGRES__DSN` → `postgres.dsn`. The first arg
		// to Provider below is the delimiter koanf uses to UN-flatten
		// the lowercase dotted keys into the nested struct tree.
		TransformFunc: func(key, value string) (string, any) {
			key = strings.TrimPrefix(key, EnvPrefix)
			key = strings.ReplaceAll(key, EnvSeparator, ".")
			return strings.ToLower(key), value
		},
	}
	if err := k.Load(envprovider.Provider(".", envOpts), nil); err != nil {
		return AppConfig{}, fmt.Errorf("config: load env: %w", err)
	}

	var out AppConfig
	if err := k.UnmarshalWithConf("", &out, koanf.UnmarshalConf{Tag: "koanf"}); err != nil {
		return AppConfig{}, fmt.Errorf("config: unmarshal: %w", err)
	}

	if err := validate(out); err != nil {
		return AppConfig{}, err
	}
	return out, nil
}

// structProvider adapts an [AppConfig] value into a koanf provider so
// Defaults() can layer underneath file + env without a YAML file.
//
// Implements koanf.Provider with a manual YAML round-trip — koanf's
// own struct provider is in a separate package; this avoids the dep.
func structProvider(cfg AppConfig) koanf.Provider {
	return &inMemoryProvider{cfg: cfg}
}

type inMemoryProvider struct {
	cfg AppConfig
}

func (p *inMemoryProvider) ReadBytes() ([]byte, error) {
	return yaml.Parser().Marshal(structToMap(p.cfg))
}

func (p *inMemoryProvider) Read() (map[string]any, error) {
	return structToMap(p.cfg), nil
}

// structToMap walks AppConfig fields → map[string]any, honouring
// `koanf` struct tags. Hand-rolled because reflection would pull in
// koanf-internal helpers we don't depend on directly.
func structToMap(cfg AppConfig) map[string]any {
	previous := make([]map[string]any, len(cfg.JWT.PreviousKeys))
	for i, p := range cfg.JWT.PreviousKeys {
		previous[i] = map[string]any{"key_id": p.KeyID, "signing_key": p.SigningKey}
	}
	rl := func(l RouteLimit) map[string]any {
		return map[string]any{"per_minute": l.PerMinute, "burst": l.Burst}
	}
	return map[string]any{
		"env":  cfg.Env,
		"http": map[string]any{"trusted_proxies": cfg.HTTP.TrustedProxies},
		"rate_limit": map[string]any{
			"login":                rl(cfg.RateLimit.Login),
			"refresh":              rl(cfg.RateLimit.Refresh),
			"tenant_registration":  rl(cfg.RateLimit.TenantRegistration),
			"change_password":      rl(cfg.RateLimit.ChangePassword),
			"admin_password_reset": rl(cfg.RateLimit.AdminPasswordReset),
			"email_change":         rl(cfg.RateLimit.EmailChange),
			"create_user":          rl(cfg.RateLimit.CreateUser),
			"user_activation":      rl(cfg.RateLimit.UserActivation),
			"company_choice":       rl(cfg.RateLimit.CompanyChoice),
			"mfa":                  rl(cfg.RateLimit.Mfa),
			"bulk_import":          rl(cfg.RateLimit.BulkImport),
			"shared_document":      rl(cfg.RateLimit.SharedDocument),
			"captcha_challenge":    rl(cfg.RateLimit.CaptchaChallenge),
		},
		"argon2": map[string]any{
			"max_concurrent": cfg.Argon2.MaxConcurrent,
			"queue_timeout":  cfg.Argon2.QueueTimeout.String(),
			"max_per_person": cfg.Argon2.MaxPerPerson, "reserved_authenticated": cfg.Argon2.ReservedAuthenticated,
		},
		"object_store": map[string]any{
			"endpoint": cfg.ObjectStore.Endpoint, "region": cfg.ObjectStore.Region, "bucket": cfg.ObjectStore.Bucket,
			"access_key_id": cfg.ObjectStore.AccessKeyID, "secret_access_key": cfg.ObjectStore.SecretAccessKey,
			"use_tls": cfg.ObjectStore.UseTLS, "retention_years": cfg.ObjectStore.RetentionYears,
		},
		"documents": map[string]any{
			"gotenberg_url": cfg.Documents.GotenbergURL, "render_timeout": cfg.Documents.RenderTimeout.String(),
			"share_link_default_days": cfg.Documents.ShareLinkDefaultDays,
		},
		"pagination": map[string]any{"cursor_keys": cfg.Pagination.CursorKeys},
		"identity": map[string]any{
			"lockout_key": cfg.Identity.LockoutKey, "temporary_password_ttl": cfg.Identity.TemporaryPasswordTTL.String(),
			"mfa_keys": cfg.Identity.MfaKeys, "staff_mfa": cfg.Identity.StaffMfa,
			"sign_in_captcha": cfg.Identity.SignInCaptcha, "captcha_key": cfg.Identity.CaptchaKey,
		},
		"listen": map[string]any{
			"api":          cfg.Listen.API,
			"admin":        cfg.Listen.Admin,
			"worker_admin": cfg.Listen.WorkerAdmin,
		},
		"postgres": map[string]any{"dsn": cfg.Postgres.DSN},
		"redis": map[string]any{
			"addr": cfg.Redis.Addr, "password": cfg.Redis.Password, "db": cfg.Redis.DB,
		},
		"jwt": map[string]any{
			"key_id": cfg.JWT.KeyID, "signing_key": cfg.JWT.SigningKey,
			"previous_keys": previous,
		},
		"refresh": map[string]any{
			"absolute_ttl": cfg.Refresh.AbsoluteTTL.String(),
			"sliding_ttl":  cfg.Refresh.SlidingTTL.String(),
			"grace_window": cfg.Refresh.GraceWindow.String(),
			"family_cap":   cfg.Refresh.FamilyCap,
		},
		"otel": map[string]any{
			"service_name":    cfg.OTel.ServiceName,
			"service_version": cfg.OTel.ServiceVersion,
			"otlp_endpoint":   cfg.OTel.OTLPEndpoint,
			"sample_ratio":    cfg.OTel.SampleRatio,
		},
	}
}

// Common errors surface as exported sentinels so the `cmd/api` startup
// can branch on them (e.g. log a friendlier "you forgot to set
// $LEADKART_POSTGRES__DSN").

// ErrMissingPostgres is returned when Postgres.DSN is empty.
var ErrMissingPostgres = errors.New("config: Postgres.DSN required (set LEADKART_POSTGRES__DSN)")

// ErrMissingRedis is returned when Redis.Addr is empty.
var ErrMissingRedis = errors.New("config: Redis.Addr required (set LEADKART_REDIS__ADDR)")

// ErrMissingJWTKeyID is returned when JWT.KeyID is empty.
var ErrMissingJWTKeyID = errors.New("config: JWT.KeyID required (set LEADKART_JWT__KEY_ID)")

// ErrJWTKeyTooShort is returned when JWT.SigningKey < 32 bytes (RFC 7518 §3.2).
var ErrJWTKeyTooShort = errors.New("config: JWT.SigningKey must be ≥32 bytes (RFC 7518 §3.2)")

// ErrMissingLockoutKey is returned in production when Identity.LockoutKey is empty.
var ErrMissingLockoutKey = errors.New("config: Identity.LockoutKey required in production (set LEADKART_IDENTITY__LOCKOUT_KEY to `openssl rand -base64 32`)")

// ErrMissingCursorKeys is returned in staging and production when Pagination.CursorKeys is empty.
var ErrMissingCursorKeys = errors.New("config: Pagination.CursorKeys required in staging and production (set LEADKART_PAGINATION__CURSOR_KEYS to <id>:<openssl rand -base64 32>)")

// ErrMissingCaptchaKey is returned when the sign-in captcha is required without its key.
var ErrMissingCaptchaKey = errors.New("config: Identity.CaptchaKey required when Identity.SignInCaptcha is required (set LEADKART_IDENTITY__CAPTCHA_KEY to `openssl rand -base64 32`)")

// ErrMissingMfaKeys is returned in production when Identity.MfaKeys is empty.
var ErrMissingMfaKeys = errors.New("config: Identity.MfaKeys required in production (set LEADKART_IDENTITY__MFA_KEYS to <id>:<openssl rand -base64 32>)")

// ErrPlaceholderSecret is returned when a `secret:` field carries a
// known-placeholder value (e.g. `CHANGE_ME`, dev defaults). Refuses
// boot per [security.md] "Secrets integrity — startup validator".
var ErrPlaceholderSecret = errors.New("config: placeholder secret detected — refusing to boot")

// The environments a binary runs in: a closed set, matched exactly (review sec1 M1).
const (
	EnvDevelopment = "development"
	EnvTest        = "test"
	EnvStaging     = "staging"
	EnvProduction  = "production"
)

// ProductionLike reports whether the config runs under production's gates: production, and staging,
// which holds production data under production controls (spec call 14).
func (c AppConfig) ProductionLike() bool { return c.Env == EnvProduction || c.Env == EnvStaging }

// EphemeralMfaKeyAllowed reports whether env may seal MFA secrets under a per-process key when no
// keyring is configured: development and test only. Anywhere else such a key would make every
// factor unreadable after a restart and differ per replica.
func EphemeralMfaKeyAllowed(env string) bool { return env == EnvDevelopment || env == EnvTest }

// devMfaKeyIDPrefix and devMfaKey are the dev stack's committed MFA key (docker/compose.yml): never
// accepted outside development and test, by id or by value, since the repository holds it.
const (
	devMfaKeyIDPrefix = "dev"
	devMfaKey         = "J5x3P84gatK44lroUXdtDSISnPsPW360j3yz/TXO2wE="
)
