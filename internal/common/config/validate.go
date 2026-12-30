package config

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpmw"
)

// placeholderMarkers are CASE-INSENSITIVE SUBSTRINGS the validator
// looks for inside any secret. Substring match (vs exact-match list)
// catches realistic unsubstituted templates without being so greedy
// it false-positives on legitimate high-entropy keys.
//
// Inclusion criterion: a substring this distinctive is overwhelmingly
// indicative of "operator forgot to substitute the env var", and a
// real production key containing it would be a stupendous coincidence.
// Markers like "secret", "admin", "1234", "password" were considered
// + REJECTED because real high-entropy keys frequently include those
// short substrings (e.g. a 32-byte hex key like
// "0123456789abcdef..." trivially contains "12345"). Strength
// concerns there are caught by the [minStrongEntropyBits] floor and
// the RFC 7518 §3.2 length gate, not by greedy substring matching.
//
// Sources: NIST SP 800-63B §5.1.1.2 (memorized-secret strength) +
// OWASP ASVS 4.0 V2.1.
var placeholderMarkers = []string{
	"change_me", "changeme",
	"replace_me", "replaceme",
	"set-via-env", "set_via_env",
	"<env>", "<set>",
	"please_change", "please-change", "pleasechange",
	"insert_key", "insert-key",
	"do-not-ship", "do_not_ship", "donotship",
	"dev-only", "dev_only", "devonly",
	"not-for-production", "not_for_production", "notforproduction",
	"changeit",
	"placeholder",
	"yourkeyhere", "your_key_here", "your-key-here",
	"xxxxxxxx", // common dev fixture
}

// minStrongEntropyBits is the Shannon-entropy floor for `secret:"strong"`
// fields. 128 bits is the conservative crypto-key strength threshold
// (NIST SP 800-57 Part 1 Rev. 5 §5.6 "Symmetric Key Strength —
// 128-bit security level"). For a 32-byte (256-bit) random key, the
// per-byte entropy is ~7.5 bits, so a true random key clears 240 bits
// easily; a degenerate key like 32 repeated 'a's measures ~0 bits.
const minStrongEntropyBits = 60.0

// Validate runs every gate the loader applies after merging providers.
//
// Gates:
//
//   - required scalars (Postgres.DSN, Redis.Addr, JWT.KeyID).
//   - JWT.SigningKey + each PreviousKey.SigningKey ≥ 32 bytes.
//   - No `secret:"strong"` field carries a placeholder.
//   - Refresh TTL sanity (absolute > sliding > grace; family_cap ≥ 1).
//
// Production fails strict on every gate. Dev relaxes nothing — same
// rules everywhere so contributors don't bisect "works on my machine".
func Validate(cfg AppConfig) error {
	if err := validateShared(cfg); err != nil {
		return err
	}
	if err := validateHTTP(cfg); err != nil {
		return err
	}
	if err := validateLockoutKey(cfg); err != nil {
		return err
	}
	if err := validateCursorKeys(cfg); err != nil {
		return err
	}
	if err := validateCaptcha(cfg); err != nil {
		return err
	}
	if err := validateMfa(cfg); err != nil {
		return err
	}
	if ttl := cfg.Identity.TemporaryPasswordTTL; ttl <= 0 || ttl > MaxTemporaryPasswordTTL {
		return fmt.Errorf("config: Identity.TemporaryPasswordTTL must be > 0 and at most %v (got %v)", MaxTemporaryPasswordTTL, ttl)
	}
	return validateArgon2(cfg.Argon2)
}

// ValidateWorker is [Validate] for the worker binary: the gates every binary shares
// (database, cache, JWT keys, refresh TTLs, telemetry) and none of the API's own
// (trusted proxies and per-route limits, the Argon2 gate, the phantom lockout key).
// A worker started with LEADKART_ENV=production and no trusted-proxy value used to
// refuse to boot, silently, because it was held to listener settings it never uses.
func ValidateWorker(cfg AppConfig) error { return validateShared(cfg) }

// validateLockoutKey: required in production, never a placeholder, at least 32
// random bytes once decoded, and not the JWT signing key (the point of a separate
// secret). Elsewhere an empty key is allowed (the caller derives one and warns).
func validateLockoutKey(cfg AppConfig) error {
	raw := strings.TrimSpace(cfg.Identity.LockoutKey)
	if raw == "" {
		if cfg.ProductionLike() {
			return ErrMissingLockoutKey
		}
		return nil
	}
	if isPlaceholder(raw) {
		return fmt.Errorf("%w: Identity.LockoutKey", ErrPlaceholderSecret)
	}
	b, err := cfg.Identity.LockoutKeyBytes()
	if err != nil {
		return err
	}
	if len(b) < 32 {
		return fmt.Errorf("config: Identity.LockoutKey must decode to at least 32 bytes (got %d)", len(b))
	}
	if h := shannonEntropyBits(string(b)); h < minStrongEntropyBits {
		return fmt.Errorf("config: Identity.LockoutKey entropy too low: %.1f bits < %.0f bits floor", h, minStrongEntropyBits)
	}
	if sameSecret(raw, b, cfg.JWT.SigningKey) {
		return errors.New("config: Identity.LockoutKey must differ from JWT.SigningKey (a dedicated secret is the point)")
	}
	return nil
}

// validateMfa: the staff MFA mode is required or optional in every environment, production needs the
// keyring; a keyring given anywhere must parse.
func validateMfa(cfg AppConfig) error {
	switch cfg.Identity.StaffMfa {
	case StaffMfaRequired, StaffMfaOptional:
	default:
		return fmt.Errorf("config: Identity.StaffMfa must be %q or %q (got %q)", StaffMfaRequired, StaffMfaOptional, cfg.Identity.StaffMfa)
	}
	keys, err := cfg.Identity.MfaKeyring()
	if err != nil {
		return err
	}
	if len(keys) == 0 && cfg.ProductionLike() {
		return ErrMissingMfaKeys
	}
	if !EphemeralMfaKeyAllowed(cfg.Env) {
		devBytes, _ := decodeBase64Any(devMfaKey) // the committed constant always decodes
		for _, k := range keys {
			if strings.HasPrefix(k.ID, devMfaKeyIDPrefix) || subtle.ConstantTimeCompare(k.Key, devBytes) == 1 {
				return fmt.Errorf("config: Identity.MfaKeys holds the dev stack's committed key (id %q): refused outside %s and %s", k.ID, EnvDevelopment, EnvTest)
			}
		}
	}
	return nil
}

// validateCaptcha: the sign-in captcha is off or required; its key, wherever given, is a strong
// secret of its own, and required needs it.
func validateCaptcha(cfg AppConfig) error {
	mode, key := cfg.Identity.SignInCaptcha, cfg.Identity.CaptchaKey
	if mode != CaptchaOff && mode != CaptchaRequired {
		return fmt.Errorf("config: Identity.SignInCaptcha must be %q or %q (got %q)", CaptchaOff, CaptchaRequired, mode)
	}
	if key == "" {
		if mode == CaptchaRequired {
			return ErrMissingCaptchaKey
		}
		return nil
	}
	if err := validateStrongSecret(key, "Identity.CaptchaKey"); err != nil {
		return err
	}
	return validateCaptchaKeyUnshared(cfg, strings.TrimSpace(key))
}

// validateCaptchaKeyUnshared refuses a captcha key that is another configured secret, comparing
// the key as written and as the bytes it decodes to with every form of the other.
func validateCaptchaKeyUnshared(cfg AppConfig, key string) error {
	type secret struct{ name, value string }
	others := []secret{
		{"JWT.SigningKey", cfg.JWT.SigningKey},
		{"Identity.LockoutKey", cfg.Identity.LockoutKey},
		{"ObjectStore.SecretAccessKey", cfg.ObjectStore.SecretAccessKey},
	}
	for i, p := range cfg.JWT.PreviousKeys {
		others = append(others, secret{fmt.Sprintf("JWT.PreviousKeys[%d].SigningKey", i), p.SigningKey})
	}
	mfa, err := cfg.Identity.MfaKeyring()
	if err != nil {
		return err
	}
	cursors, err := cfg.Pagination.CursorKeyring()
	if err != nil {
		return err
	}
	addRing := func(name string, ring []RingKey) {
		for _, k := range ring {
			others = append(others, secret{name, base64.StdEncoding.EncodeToString(k.Key)})
		}
	}
	addRing("Identity.MfaKeys", mfa)
	addRing("Pagination.CursorKeys", cursors)

	forms := [][]byte{[]byte(key)}
	if decoded, ok := decodeBase64Any(key); ok && len(decoded) > 0 {
		forms = append(forms, decoded)
	}
	for _, o := range others {
		for _, form := range forms {
			if sameSecret(key, form, o.value) {
				return fmt.Errorf("config: Identity.CaptchaKey must differ from %s (a dedicated secret)", o.name)
			}
		}
	}
	return nil
}

// sameSecret reports whether a key (as written, and as the bytes it is used as) is
// another secret in ANY of the forms that one can be read: the string as written,
// its UTF-8 bytes (what the JWT issuer signs with), and, when it is itself base64,
// the bytes it decodes to. Comparing only the strings let
// LOCKOUT_KEY = base64(JWT key bytes) pass as a "dedicated" secret.
func sameSecret(raw string, key []byte, other string) bool {
	o := strings.TrimSpace(other)
	if o == "" {
		return false
	}
	if raw == o || bytes.Equal(key, []byte(o)) {
		return true
	}
	decoded, ok := decodeBase64Any(o)
	return ok && len(decoded) > 0 && bytes.Equal(key, decoded)
}

func validateShared(cfg AppConfig) error {
	if err := validateEnv(cfg.Env); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Postgres.DSN) == "" {
		return ErrMissingPostgres
	}
	if strings.TrimSpace(cfg.Redis.Addr) == "" {
		return ErrMissingRedis
	}
	if strings.TrimSpace(cfg.JWT.KeyID) == "" {
		return ErrMissingJWTKeyID
	}

	// Placeholder check runs BEFORE the length gate: a placeholder is
	// more actionable as an error than "key too short" — operator sees
	// "you forgot to substitute the env var" rather than "configure
	// a longer key" (and then they configure CHANGE_MEEEEEEEE...).
	//
	// Strong tier (JWT signing keys) gets all three gates: placeholder
	// match, length floor (RFC 7518 §3.2 — HS256 ≥32 bytes), entropy
	// floor (defends against degenerate keys like "aaaaaaaa..." which
	// pass length but trivially succumb to brute-force).
	if err := validateStrongSecret(cfg.JWT.SigningKey, "JWT.SigningKey"); err != nil {
		return err
	}
	for i, p := range cfg.JWT.PreviousKeys {
		if strings.TrimSpace(p.KeyID) == "" {
			return fmt.Errorf("config: JWT.PreviousKeys[%d].KeyID required", i)
		}
		if err := validateStrongSecret(p.SigningKey, fmt.Sprintf("JWT.PreviousKeys[%d].SigningKey", i)); err != nil {
			return err
		}
	}

	// Weak tier — Redis password, optional. Placeholder check only;
	// length isn't enforced (managed Redis often has long
	// auto-generated passwords; user-supplied weak passwords are an
	// out-of-scope problem for this layer).
	if err := validateWeakSecret(cfg.Redis.Password, "Redis.Password"); err != nil {
		return err
	}

	// Connection-string tier — the DSN itself shouldn't carry a
	// placeholder password embedded inline (postgres://user:CHANGEME@host).
	if err := validateConnectionString(cfg.Postgres.DSN, "Postgres.DSN"); err != nil {
		return err
	}

	if err := validateRefresh(cfg.Refresh); err != nil {
		return err
	}

	if err := validateDocuments(cfg); err != nil {
		return err
	}

	// OTel sanity.
	if cfg.OTel.SampleRatio < 0 || cfg.OTel.SampleRatio > 1 {
		return fmt.Errorf("config: OTel.SampleRatio must be in [0,1] (got %v)", cfg.OTel.SampleRatio)
	}
	return nil
}

// validateRefresh checks the refresh-token lifetimes against each other.
func validateRefresh(r RefreshConfig) error {
	if r.AbsoluteTTL <= 0 {
		return errors.New("config: Refresh.AbsoluteTTL must be positive")
	}
	if r.AbsoluteTTL > MaxRefreshAbsoluteTTL {
		return fmt.Errorf("config: Refresh.AbsoluteTTL %s exceeds the %s cap", r.AbsoluteTTL, MaxRefreshAbsoluteTTL)
	}
	if r.SlidingTTL <= 0 {
		return errors.New("config: Refresh.SlidingTTL must be positive")
	}
	if r.AbsoluteTTL <= r.SlidingTTL {
		return errors.New("config: Refresh.AbsoluteTTL must exceed Refresh.SlidingTTL")
	}
	if r.SlidingTTL <= r.GraceWindow {
		return errors.New("config: Refresh.SlidingTTL must exceed Refresh.GraceWindow")
	}
	if r.GraceWindow < 0 {
		return errors.New("config: Refresh.GraceWindow must not be negative (0 is the strict rotation)")
	}
	if r.GraceWindow > MaxRefreshGraceWindow {
		return fmt.Errorf("config: Refresh.GraceWindow %s exceeds the %s cap: a longer window is a longer time a stolen just-rotated token can be raced", r.GraceWindow, MaxRefreshGraceWindow)
	}
	if r.FamilyCap < 1 {
		return errors.New("config: Refresh.FamilyCap must be ≥1")
	}
	return nil
}

// MinRetentionYears is the least Object Lock period production accepts for documents.
const MinRetentionYears = 8

// maxShareLinkDays is the longest a share link may live.
const maxShareLinkDays = 30

// validateDocuments gates the object store and the renderer (ADR 0091), which both binaries use.
func validateDocuments(cfg AppConfig) error {
	if err := validateWeakSecret(cfg.ObjectStore.SecretAccessKey, "ObjectStore.SecretAccessKey"); err != nil {
		return err
	}
	if cfg.Documents.RenderTimeout <= 0 {
		return fmt.Errorf("config: documents.render_timeout must be positive (got %v)", cfg.Documents.RenderTimeout)
	}
	if d := cfg.Documents.ShareLinkDefaultDays; d < 1 || d > maxShareLinkDays {
		return fmt.Errorf("config: documents.share_link_default_days must be in [1,%d] (got %d)", maxShareLinkDays, d)
	}
	if !cfg.ProductionLike() {
		return nil
	}
	s := cfg.ObjectStore
	for _, f := range []struct{ name, value string }{
		{"object_store.endpoint", s.Endpoint},
		{"object_store.region", s.Region},
		{"object_store.bucket", s.Bucket},
		{"object_store.exports_bucket", s.ExportsBucket},
		{"object_store.access_key_id", s.AccessKeyID},
		{"object_store.secret_access_key", s.SecretAccessKey},
		{"documents.gotenberg_url", cfg.Documents.GotenbergURL},
	} {
		if strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("config: %s is required in staging and production", f.name)
		}
	}
	if s.ExportsBucket == s.Bucket {
		return errors.New("config: object_store.exports_bucket must differ from object_store.bucket, whose objects cannot be deleted")
	}
	if !s.UseTLS {
		return errors.New("config: object_store.use_tls must be true in staging and production")
	}
	if s.RetentionYears < MinRetentionYears {
		return fmt.Errorf("config: object_store.retention_years must be at least %d in staging and production (got %d)", MinRetentionYears, s.RetentionYears)
	}
	return nil
}

// Bounds of the Argon2 gate: at least one slot, and not so many that the memory
// the gate exists to bound (slots x ~19.5 MiB) could reach the container limit.
const (
	maxArgon2Concurrent = 64
	minArgon2Queue      = 100 * time.Millisecond
	maxArgon2Queue      = 30 * time.Second
)

func validateArgon2(c Argon2Config) error {
	if c.MaxConcurrent < 1 || c.MaxConcurrent > maxArgon2Concurrent {
		return fmt.Errorf("config: Argon2.MaxConcurrent must be in [1,%d] (got %d)", maxArgon2Concurrent, c.MaxConcurrent)
	}
	if c.QueueTimeout < minArgon2Queue || c.QueueTimeout > maxArgon2Queue {
		return fmt.Errorf("config: Argon2.QueueTimeout must be in [%s,%s] (got %s)", minArgon2Queue, maxArgon2Queue, c.QueueTimeout)
	}
	if c.MaxPerPerson < 1 || c.MaxPerPerson > c.MaxConcurrent {
		return fmt.Errorf("config: Argon2.MaxPerPerson must be in [1,%d] (got %d)", c.MaxConcurrent, c.MaxPerPerson)
	}
	if c.ReservedAuthenticated < 0 || c.ReservedAuthenticated >= c.MaxConcurrent {
		return fmt.Errorf("config: Argon2.ReservedAuthenticated must be in [0,%d) so anonymous work keeps at least one slot (got %d)", c.MaxConcurrent, c.ReservedAuthenticated)
	}
	return nil
}

// maxRouteBurst bounds a per-route bucket: a burst in the thousands is a limit
// in name only.
const maxRouteBurst = 1000

// validateHTTP gates the trusted-proxy list and the per-route rate limits.
//
// Outside production an empty list is allowed (trust nobody). In production the
// operator must decide: a list of the proxy addresses, or the word "none" for a
// directly exposed API. An unset value is a start-up error there, because
// behind a BFF it silently puts every user into one rate-limit bucket per
// credential route. A production list is also refused when it is wider than
// /8 (IPv4) or /32 (IPv6), or leaves the private / loopback / link-local /
// CGNAT / ULA ranges.
func validateHTTP(cfg AppConfig) error {
	trusted, err := httpmw.ParseTrustedProxies(cfg.HTTP.TrustedProxies)
	if err != nil {
		return fmt.Errorf("config: HTTP.TrustedProxies: %w", err)
	}
	if cfg.ProductionLike() {
		if len(trusted) == 0 && !strings.EqualFold(strings.TrimSpace(cfg.HTTP.TrustedProxies), httpmw.NoTrustedProxies) {
			return errors.New("config: HTTP.TrustedProxies is required in production: set LEADKART_HTTP__TRUSTED_PROXIES to the address or CIDR of the BFF / ingress in front of the API, or to \"none\" if the API is directly exposed")
		}
		if err := httpmw.ValidateProductionTrustedProxies(trusted); err != nil {
			return fmt.Errorf("config: HTTP.TrustedProxies: %w", err)
		}
		if !httpmw.TrustedProxiesAllowWide(cfg.HTTP.TrustedProxies) {
			if err := httpmw.ValidateSingleHostTrustedProxies(trusted); err != nil {
				return fmt.Errorf("config: HTTP.TrustedProxies: %w", err)
			}
		}
	}
	for _, r := range []struct {
		name  string
		limit RouteLimit
	}{
		{"login", cfg.RateLimit.Login},
		{"refresh", cfg.RateLimit.Refresh},
		{"tenant_registration", cfg.RateLimit.TenantRegistration},
		{"change_password", cfg.RateLimit.ChangePassword},
		{"admin_password_reset", cfg.RateLimit.AdminPasswordReset},
		{"email_change", cfg.RateLimit.EmailChange},
		{"create_user", cfg.RateLimit.CreateUser},
		{"user_activation", cfg.RateLimit.UserActivation},
		{"company_choice", cfg.RateLimit.CompanyChoice},
		{"mfa", cfg.RateLimit.Mfa},
		{"bulk_import", cfg.RateLimit.BulkImport},
		{"shared_document", cfg.RateLimit.SharedDocument},
		{"captcha_challenge", cfg.RateLimit.CaptchaChallenge},
	} {
		// !(>0) also rejects NaN; IsInf rejects +Inf (a limit that never limits).
		if !(r.limit.PerMinute > 0) || math.IsInf(r.limit.PerMinute, 0) || r.limit.Burst < 1 || r.limit.Burst > maxRouteBurst {
			return fmt.Errorf("config: RateLimit.%s needs a finite PerMinute > 0 and 1 <= Burst <= %d (got %v, %d)",
				r.name, maxRouteBurst, r.limit.PerMinute, r.limit.Burst)
		}
	}
	// The per-person sign-in bucket must let the wrong passwords reach the lockout, and
	// be full again when the lock lifts.
	login := cfg.RateLimit.Login
	if login.Burst < MinLoginBurst {
		return fmt.Errorf("config: RateLimit.login burst must be at least %d so a person's wrong passwords reach the account lockout (423) before a 429 (got %d)",
			MinLoginBurst, login.Burst)
	}
	if login.PerMinute*LoginLockoutDuration.Minutes() < float64(login.Burst) {
		return fmt.Errorf("config: RateLimit.login must refill its burst within the %v account lockout, so a person who waits it out is not met by a 429: PerMinute >= Burst / %v (got %v, %d)",
			LoginLockoutDuration, LoginLockoutDuration.Minutes(), login.PerMinute, login.Burst)
	}
	return nil
}

// MinLoginBurst is the least burst of the per-person sign-in bucket: the account
// lockout's MaxFailedLogins (10) wrong passwords plus two more answers, so a person
// sees the lockout's 423, not a 429. cmd/api pins it to person.MaxFailedLogins + 2
// (the config package does not import a module's domain).
const MinLoginBurst = 12

// LoginLockoutDuration is how long the account lockout holds an account once its wrong
// passwords reach the threshold (person.LockoutDuration, 15 minutes; cmd/api pins the
// two equal). The sign-in bucket must refill its whole burst within it, so a person who
// waits out the lock does not then meet a 429 from the bucket they emptied reaching it.
const LoginLockoutDuration = 15 * time.Minute

// isPlaceholder reports whether s contains a known placeholder
// substring. Case-folded; trims whitespace at the boundaries. The
// substring check is intentionally aggressive (vs the previous
// exact-match list) so dev-only literals like "dev-only-do-not-ship"
// or "changeit" are rejected even when wrapped in surrounding text.
func isPlaceholder(s string) bool {
	folded := strings.ToLower(strings.TrimSpace(s))
	if folded == "" {
		return false // empty is rejected by the length gate, not here
	}
	for _, marker := range placeholderMarkers {
		if strings.Contains(folded, marker) {
			return true
		}
	}
	return false
}

// shannonEntropyBits estimates the Shannon entropy of s in bits over
// a uniform alphabet derived from the byte distribution. Returns 0
// for empty or single-byte strings. This is a coarse defence against
// degenerate keys (e.g. 32 bytes of 'a') that pass the length gate
// but trivially fail to dictionary attacks. Real random keys clear
// the [minStrongEntropyBits] floor by orders of magnitude.
//
// Algorithm: H = -Σ p_i log2(p_i), scaled by len(s). For a 32-byte
// uniformly-random key over 256 symbols, expected H ≈ 8 bits/byte ×
// 32 = 256 bits. For "aaaa...a" (one symbol), H = 0.
func shannonEntropyBits(s string) float64 {
	if len(s) < 2 {
		return 0
	}
	counts := make(map[byte]int, len(s))
	for i := range len(s) {
		counts[s[i]]++
	}
	n := float64(len(s))
	var h float64
	for _, c := range counts {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h * n
}

// validateStrongSecret enforces the full strong-tier gate:
// placeholder match, RFC 7518 §3.2 length floor (≥32 bytes for
// HS256), and Shannon-entropy floor.
func validateStrongSecret(s, name string) error {
	if isPlaceholder(s) {
		return fmt.Errorf("%w: %s", ErrPlaceholderSecret, name)
	}
	if len(s) < 32 {
		return fmt.Errorf("%w: %s got %d bytes", ErrJWTKeyTooShort, name, len(s))
	}
	if h := shannonEntropyBits(s); h < minStrongEntropyBits {
		return fmt.Errorf("config: %s entropy too low: %.1f bits < %.0f bits floor (likely a degenerate / repeating value)",
			name, h, minStrongEntropyBits)
	}
	return nil
}

// validateWeakSecret enforces only the placeholder gate. Empty
// values are accepted (the secret is optional, e.g. Redis without
// auth).
func validateWeakSecret(s, name string) error {
	if isPlaceholder(s) {
		return fmt.Errorf("%w: %s", ErrPlaceholderSecret, name)
	}
	return nil
}

// validateConnectionString rejects DSNs that carry a placeholder
// substring anywhere (typically the embedded password segment in a
// `postgres://user:CHANGEME@host` style URI).
func validateConnectionString(s, name string) error {
	if isPlaceholder(s) {
		return fmt.Errorf("%w: %s contains a placeholder marker", ErrPlaceholderSecret, name)
	}
	return nil
}

// validateEnv refuses an Env outside the closed set (review sec1 M1), case-sensitive.
func validateEnv(env string) error {
	switch env {
	case EnvDevelopment, EnvTest, EnvStaging, EnvProduction:
		return nil
	}
	return fmt.Errorf("config: Env must be exactly one of %q, %q, %q or %q (got %q)", EnvDevelopment, EnvTest, EnvStaging, EnvProduction, env)
}

// validateCursorKeys: the cursor keyring parses wherever it is given and is required in staging and
// production (list cursors are sealed under it, ADR 0089 §3); development and test run on a process key.
func validateCursorKeys(cfg AppConfig) error {
	keys, err := cfg.Pagination.CursorKeyring()
	if err != nil {
		return err
	}
	if len(keys) == 0 && cfg.ProductionLike() {
		return ErrMissingCursorKeys
	}
	return nil
}
