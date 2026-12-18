// Package jwt issues + verifies LeadKart access tokens.
//
// Per LeadKart .NET security.md "Access token" + "JWT signing key" canon
// + RFC 7515 (JWS) + RFC 7517 (JWK) + RFC 8725 (JWT BCP) + RFC 9700
// (OAuth 2.0 Security BCP):
//
//   - 10-minute access-token lifetime; ClockSkew 60s.
//   - Required claims: sub (PersonId — global identity, NEVER changes
//     during session), tenant_id, tenant_slug, membership_id,
//     security_stamp, is_platform, is_super_user, jti.
//   - HMAC-SHA256 (HS256) signing — single-key rotation via kid header
//   - accepted PreviousSigningKeys list.
//
// JWT is the access-token-only path. Refresh tokens are opaque + stored
// hash-only per [refreshtoken.Family] — issued + verified by
// [internal/identity/app/refreshmint], not this package.
package jwt

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
)

// AccessTokenTTL is the per-token absolute expiry — 10 min per security.md.
const AccessTokenTTL = 10 * time.Minute

// ClockSkew is the leeway granted on exp/nbf comparison — 60 sec per
// security.md (Auth0/Okta canon — tolerate small server-clock drift).
const ClockSkew = 60 * time.Second

// IssuerClaim + AudienceClaim are the wire-stable iss + aud values
// pinned per RFC 7519 §4.1.1 (iss) + §4.1.3 (aud) and required by
// RFC 8725 §3.10/§3.11 ("Always Validate Issuer and Audience"). A
// token signed by a different LeadKart deployment / environment /
// sibling service that happens to share the HS256 secret would
// otherwise verify here — pinning iss + aud to LeadKart's own
// identifier closes the cross-environment confusion vector.
//
// Named *Claim (vs Issuer / Audience plain) so they don't clash
// with the [Issuer] struct type.
//
// ImpersonationAudienceClaim distinguishes scoped impersonation
// tokens (per ADR 0045) from regular API tokens. Both audiences are
// accepted by [Verify]; the audience is preserved in the parsed
// claims so route-level middleware can REJECT impersonation tokens
// at endpoints that shouldn't accept them (e.g. opening a sub-
// impersonation from inside an impersonation session).
const (
	IssuerClaim                = "leadkart-identity"
	AudienceClaim              = "leadkart-api"
	ImpersonationAudienceClaim = "leadkart-impersonation"
)

// ErrInvalidToken is returned by [Issuer.Verify] when the token is
// expired, signature-invalid, kid-unknown, or any other shape failure.
// Caller maps to HTTP 401; intentionally generic to avoid leaking which
// failure mode hit.
var ErrInvalidToken = errors.New("jwt: invalid token")

// SigningKey carries one key plus its kid header value. Multi-key
// rotation per security.md "Key history" — Issuer holds the current
// key + accepts a list of previous keys for verification only.
type SigningKey struct {
	KeyID  string // emitted as `kid` JWT header, used to route on Verify
	Secret []byte // HS256 secret — minimum 32 bytes per RFC 7518 §3.2
}

// Claims is the LeadKart-shaped JWT payload. Marshals into the standard
// `RegisteredClaims` JSON object (jti=Iss, sub, exp, nbf, iat) plus our
// custom claims with snake_case names matching the .NET version.
//
// Act is the RFC 8693 §4.1 actor claim — non-nil ONLY for scoped
// impersonation tokens per ADR 0045. When set, it identifies the
// ORIGINAL operator (the one who started the impersonation session);
// Subject + TenantID identify the IMPERSONATED context.
type Claims struct {
	jwtv5.RegisteredClaims

	TenantID      string   `json:"tenant_id"`
	TenantSlug    string   `json:"tenant_slug"`
	MembershipID  string   `json:"membership_id"`
	SecurityStamp string   `json:"security_stamp"`
	IsPlatform    bool     `json:"is_platform"`
	IsSuperUser   bool     `json:"is_super_user"`
	Permissions   []string `json:"permission,omitzero"` // multi-valued

	// Rank is the ADR 0069 seniority (0 = owner ... 99 = none; lower is more
	// senior). nil on tokens minted before the claim existed and on
	// impersonation tokens: nil means RankNone (no authority), NEVER 0, which
	// is the owner. Pointer + omitzero keeps "absent" distinct from 0.
	Rank *int `json:"rank,omitzero"`

	// MustChangePassword is true while the Person behind the token holds a
	// temporary credential (ADR 0053 / plan D8): every authenticated route
	// except the pinned allowlist in authn answers 403 password_change_required.
	// Login and refresh mint it from the stored Person, so it survives refresh and
	// disappears with the first token minted after the password change. Tokens
	// minted before the claim existed carry no flag and read as false.
	MustChangePassword bool `json:"must_change_password,omitzero"`

	// FamilyID is the refresh-token family (the session) this token was minted for:
	// login and refresh set it, so "sign out my OTHER devices" can keep this one, and
	// authn refuses the token once the session is no longer the person's one current
	// session (one device at a time, ADR 0068 D15: 401 session_replaced). An
	// impersonation token carries its OPERATOR's session (it has no refresh path of its
	// own) and dies with it. A token without one is refused (401 unauthenticated).
	FamilyID string `json:"family_id,omitzero"`

	// Amr is how the session's sign-in authenticated (RFC 8176): ["pwd"], or ["pwd","otp"] when a
	// second factor was given at sign-in (the family's mfa_at; production lane Task 14). A refresh
	// carries the family's value.
	Amr []string `json:"amr,omitzero"`

	// StepUpAt is when the session last stepped up with a second factor (unix seconds), omitted when
	// it never did: the family's step_up_at, carried by every refresh (production lane Task 15). The
	// impersonation gate wants it within [StepUpFreshFor], a scoped request into another company
	// within [StepUpLastsFor].
	StepUpAt int64 `json:"step_up_at,omitzero"`

	// Act carries the RFC 8693 actor claim for impersonation tokens.
	// Nil for regular tokens. Read-only at the verification layer;
	// only the Issue() path populates it.
	Act *ActClaim `json:"act,omitzero"`
}

// ActClaim is the RFC 8693 §4.1 actor claim payload — identifies the
// original operator + session under which a scoped impersonation
// token was minted. Audit middleware consumes this to populate the
// act_operator_id + act_session_id + act_reason columns on
// audit_log_entry per ADR 0045.
//
// The shape mirrors RFC 8693's nested-act recommendation: `sub` is
// the actor's identifier; LeadKart-canonical extension fields
// (session_id, reason) carry the operational context.
type ActClaim struct {
	Sub       string `json:"sub"`        // RFC 8693 §4.1 — actor's subject
	SessionID string `json:"session_id"` // impersonation session ID (links to store)
	Reason    string `json:"reason"`     // denormalised from session — at-rest queryable
	// SuperUser is the operator's own is_super_user flag: the session token is downgraded, and the
	// audit flags the Super Admin from here (ADR 0087).
	SuperUser bool `json:"su,omitzero"`
}

// IsImpersonation reports whether these claims came from an
// impersonation token. Convenience over Claims.Act != nil — route-
// level middleware uses this to reject impersonation tokens at
// endpoints that don't accept them (e.g. POST /v1/platform/
// impersonation/sessions — no sub-impersonation allowed).
func (c *Claims) IsImpersonation() bool { return c != nil && c.Act != nil }

// IssueArgs are the per-call inputs to [Issuer.Issue]. Each value is
// pre-resolved by the application service; this package does no DB work.
//
// Audience overrides the default [AudienceClaim] — used by the
// impersonation flow to mint tokens with [ImpersonationAudienceClaim].
// Empty Audience falls back to AudienceClaim.
//
// TTL overrides [AccessTokenTTL] — used by the impersonation flow
// to bound the scoped token to the session lifetime. Zero TTL falls
// back to AccessTokenTTL.
//
// Act is the RFC 8693 actor claim — populated ONLY for impersonation
// tokens. Nil for regular tokens.
type IssueArgs struct {
	PersonID      string // sub claim
	TenantID      string
	TenantSlug    string
	MembershipID  string
	SecurityStamp string
	IsPlatform    bool
	IsSuperUser   bool
	Permissions   []string
	Rank          *int // ADR 0069; nil omits the claim (impersonation tokens)

	// MustChangePassword mints the must_change_password claim (login and refresh
	// pass the stored Person's flag; impersonation tokens never set it).
	MustChangePassword bool

	// FamilyID mints the family_id claim: login and refresh pass the session's
	// refresh-token family; an impersonation token passes its operator's.
	FamilyID string

	// Amr and StepUpAt mint the amr and step_up_at claims from the session's family (zero omits).
	Amr      []string
	StepUpAt time.Time

	// Optional overrides for the impersonation path (ADR 0045).
	Audience string        // default AudienceClaim
	TTL      time.Duration // default AccessTokenTTL
	Act      *ActClaim     // default nil
}

// Issuer signs new tokens with the current key and verifies against
// the current+previous keys. Stateless — safe to share as a singleton
// once constructed (the underlying HMAC keys are immutable byte slices).
type Issuer struct {
	current  SigningKey
	previous []SigningKey // accepted for Verify only; never used to Sign
	now      func() time.Time
	// digestSecret is the secret the known browsers' digest key derives from (the lockout key); empty: the
	// current signing secret, for tests and for a development run whose lockout key is not set.
	digestSecret []byte
}

// NewIssuer wires an Issuer. previous can be nil; current.Secret MUST
// be at least 32 bytes (returns error if shorter — RFC 7518 §3.2).
//
// now is the time source — production wires time.Now; tests wire a
// fixed clock to avoid flakes around midnight UTC.
func NewIssuer(current SigningKey, previous []SigningKey, now func() time.Time) (*Issuer, error) {
	if current.KeyID == "" {
		return nil, errors.New("jwt: current SigningKey.KeyID required")
	}
	if len(current.Secret) < 32 {
		return nil, fmt.Errorf("jwt: HS256 secret must be ≥32 bytes (got %d)", len(current.Secret))
	}
	if now == nil {
		panic("jwt: NewIssuer now required")
	}
	return &Issuer{current: current, previous: previous, now: now}, nil
}

// Issue mints a fresh access token signed with the current key.
//
// jti is generated server-side as 16 random bytes hex-encoded — every
// token gets a unique id for revocation list lookup (when JWT
// blacklist ships).
func (i *Issuer) Issue(args IssueArgs) (string, error) {
	if args.PersonID == "" {
		return "", errors.New("jwt: PersonID required")
	}
	now := i.now()
	jti, err := newJTI()
	if err != nil {
		return "", err
	}
	// Audience + TTL default to the regular API token shape; the
	// impersonation flow overrides both via IssueArgs (ADR 0045).
	aud := args.Audience
	if aud == "" {
		aud = AudienceClaim
	}
	ttl := args.TTL
	if ttl <= 0 {
		ttl = AccessTokenTTL
	}
	claims := Claims{
		RegisteredClaims: jwtv5.RegisteredClaims{
			Issuer:    IssuerClaim,
			Audience:  jwtv5.ClaimStrings{aud},
			Subject:   args.PersonID,
			ID:        jti,
			IssuedAt:  jwtv5.NewNumericDate(now),
			NotBefore: jwtv5.NewNumericDate(now),
			ExpiresAt: jwtv5.NewNumericDate(now.Add(ttl)),
		},
		TenantID:      args.TenantID,
		TenantSlug:    args.TenantSlug,
		MembershipID:  args.MembershipID,
		SecurityStamp: args.SecurityStamp,
		IsPlatform:    args.IsPlatform,
		IsSuperUser:   args.IsSuperUser,
		Permissions:   args.Permissions,
		Rank:          args.Rank,

		MustChangePassword: args.MustChangePassword,
		FamilyID:           args.FamilyID,
		Amr:                args.Amr,
		StepUpAt:           unixOrZero(args.StepUpAt),
		Act:                args.Act,
	}
	tok := jwtv5.NewWithClaims(jwtv5.SigningMethodHS256, claims)
	tok.Header["kid"] = i.current.KeyID
	signed, err := tok.SignedString(i.current.Secret)
	if err != nil {
		return "", fmt.Errorf("jwt: sign: %w", err)
	}
	return signed, nil
}

// Verify parses + validates a token, returning its claims on success
// or [ErrInvalidToken] otherwise. Tries the current signing key first,
// falls through to previous keys for the rotation grace window.
//
// Validation strictness:
//   - Algorithm MUST be HS256 (RFC 8725 §3.1 alg confusion mitigation).
//   - exp + nbf checked with ClockSkew leeway.
//   - kid header MUST match a known key id (current OR previous).
//   - iss MUST equal [IssuerClaim] (RFC 7519 §4.1.1 + RFC 8725 §3.10).
//   - aud MUST be exactly one of [AudienceClaim] OR
//     [ImpersonationAudienceClaim] (RFC 7519 §4.1.3 + RFC 8725 §3.11). The
//     accepted set is closed; any other audience, or more than one, fails.
//   - the impersonation audience and the act claim agree: aud is
//     [ImpersonationAudienceClaim] if and only if act is present. Per-route
//     reach of an impersonation token (the refusal list) is authn's, keyed on
//     the act claim this check makes trustworthy.
func (i *Issuer) Verify(token string) (*Claims, error) {
	parser := jwtv5.NewParser(
		jwtv5.WithValidMethods([]string{"HS256"}),
		jwtv5.WithLeeway(ClockSkew),
		jwtv5.WithTimeFunc(i.now),
		jwtv5.WithIssuer(IssuerClaim),
		// Audience checked post-parse — see closed-set assertion below.
		// Multi-audience needs manual validation since jwtv5 only
		// supports a single WithAudience.
	)
	claims := &Claims{}
	_, err := parser.ParseWithClaims(token, claims, i.keyFor)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	// Closed-set audience enforcement — RFC 8725 §3.11. Reject any
	// token whose audience isn't in our known set. Per-route policy
	// (which audience is acceptable AT THIS ENDPOINT) is enforced by
	// the calling middleware via Claims.Audience inspection.
	if !audienceAccepted(claims.Audience) {
		return nil, fmt.Errorf("%w: unexpected audience %v", ErrInvalidToken, claims.Audience)
	}
	// ONE audience rule (ADR 0045, plan D9): the impersonation audience and the
	// act claim travel together. An ordinary token is never an impersonation
	// token, and an impersonation token never passes as an ordinary one: a token
	// with exactly one of the two is malformed whichever route it reaches.
	if (claims.Audience[0] == ImpersonationAudienceClaim) != (claims.Act != nil) {
		return nil, fmt.Errorf("%w: audience %v disagrees with the act claim", ErrInvalidToken, claims.Audience)
	}
	// An act claim names the operator and the session: one without either (act: {})
	// cannot be checked against the session store, so it is malformed.
	if claims.Act != nil && (strings.TrimSpace(claims.Act.Sub) == "" || strings.TrimSpace(claims.Act.SessionID) == "") {
		return nil, fmt.Errorf("%w: act claim without its operator or session", ErrInvalidToken)
	}
	return claims, nil
}

// keyFor resolves the verification key of a token by its kid header: the current key or one of
// the previous keys of the rotation window.
func (i *Issuer) keyFor(t *jwtv5.Token) (any, error) {
	kidRaw, ok := t.Header["kid"]
	if !ok {
		return nil, errors.New("jwt: missing kid header")
	}
	kid, ok := kidRaw.(string)
	if !ok || kid == "" {
		return nil, errors.New("jwt: malformed kid header")
	}
	if secret, ok := i.secretOf(kid); ok {
		return secret, nil
	}
	return nil, fmt.Errorf("jwt: unknown kid %q", kid)
}

// secretOf is the secret of key kid: the current one, or one of the rotation window.
func (i *Issuer) secretOf(kid string) ([]byte, bool) {
	if kid == i.current.KeyID {
		return i.current.Secret, true
	}
	for _, p := range i.previous {
		if p.KeyID == kid {
			return p.Secret, true
		}
	}
	return nil, false
}

// audienceAccepted reports whether a token's aud claim is in the
// LeadKart-accepted set (regular API tokens + impersonation tokens).
// Anything else is treated as ErrInvalidToken.
func audienceAccepted(aud jwtv5.ClaimStrings) bool {
	// Exactly one audience, from the closed set: a multi-audience token could
	// satisfy both the ordinary and the impersonation rule at once.
	return len(aud) == 1 && (aud[0] == AudienceClaim || aud[0] == ImpersonationAudienceClaim)
}

// newJTI returns a 32-char hex-encoded random id — entropy source is
// crypto/rand. Used as the jti claim for per-token revocation lookup.
func newJTI() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("jwt: rand: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ----- Company choice (ADR 0079) ---------------------------------------------

// CompanyChoiceAudienceClaim is the audience of a company-choice token: the answer to a right
// password of a person Active in several companies, exchanged for a session in the one they
// choose (POST /api/v1/auth/login/company). [Issuer.Verify] keeps its closed audience set, so a
// choice token is never an access token; [Issuer.VerifyCompanyChoice] accepts this audience only,
// so an access or impersonation token is never a choice token.
const CompanyChoiceAudienceClaim = "leadkart-company-choice"

// CompanyChoiceTTL is how long a company choice may be made after the password was proved.
const CompanyChoiceTTL = 5 * time.Minute

// CompanyChoiceClaims is the payload of a company-choice token: sub is the person who proved the
// password, Stamp their security stamp then (a credential change since makes the token stale),
// Opened how many sessions they had ever opened then (a session opened since, the choice's own
// included, makes it stale, so a choice is used once) and Offered the membership ids they may
// choose from.
type CompanyChoiceClaims struct {
	jwtv5.RegisteredClaims

	Stamp   string   `json:"stamp"`
	Opened  int      `json:"opened"`
	Offered []string `json:"offered"`
	// MfaAt is when the sign-in gave its second factor (unix seconds; zero: none): the session the
	// choice opens records it as its family's mfa_at (production lane Task 14).
	MfaAt int64 `json:"mfa_at,omitzero"`
}

// Current reports whether the choice is still good for a person whose security stamp is now stamp
// and who has now opened opened sessions: neither moved since the password was proved. The first
// choice opens a session, so the same token never opens a second one (review T4-6 M1: single use
// with no store). The count only grows (sessions are never deleted), so unlike the current
// session, which a sign-out empties again, it never comes back to the value the token holds
// (choose, sign out, choose again with the same token: refused).
func (c CompanyChoiceClaims) Current(stamp string, opened int) bool {
	return c.Stamp == stamp && c.Opened == opened
}

// CompanyChoiceArgs is what a company-choice token binds: the person, their security stamp and
// the number of sessions they ever opened, read under the lock that verified the password, and
// the memberships offered.
type CompanyChoiceArgs struct {
	PersonID      string
	SecurityStamp string
	Opened        int
	Offered       []string
	MfaAt         time.Time
}

// IssueCompanyChoice mints a company-choice token for a.PersonID, bound to a.SecurityStamp and
// a.Opened, offering a.Offered (at least one). It answers the token and when it expires
// ([CompanyChoiceTTL] from now).
func (i *Issuer) IssueCompanyChoice(a CompanyChoiceArgs) (token string, expiresAt time.Time, err error) {
	if a.PersonID == "" || a.SecurityStamp == "" || a.Opened < 0 || len(a.Offered) == 0 {
		return "", time.Time{}, errors.New("jwt: a company choice needs a person, a stamp and a company to offer")
	}
	jti, err := newJTI()
	if err != nil {
		return "", time.Time{}, err
	}
	now := i.now()
	expiresAt = now.Add(CompanyChoiceTTL)
	claims := CompanyChoiceClaims{
		RegisteredClaims: jwtv5.RegisteredClaims{
			Issuer:    IssuerClaim,
			Audience:  jwtv5.ClaimStrings{CompanyChoiceAudienceClaim},
			Subject:   a.PersonID,
			ID:        jti,
			IssuedAt:  jwtv5.NewNumericDate(now),
			ExpiresAt: jwtv5.NewNumericDate(expiresAt),
		},
		Stamp:   a.SecurityStamp,
		Opened:  a.Opened,
		Offered: a.Offered,
		MfaAt:   unixOrZero(a.MfaAt),
	}
	tok := jwtv5.NewWithClaims(jwtv5.SigningMethodHS256, claims)
	tok.Header["kid"] = i.current.KeyID
	signed, err := tok.SignedString(i.current.Secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("jwt: sign company choice: %w", err)
	}
	return signed, expiresAt.UTC(), nil
}

// VerifyCompanyChoice parses and validates a company-choice token: HS256 under a known kid, the
// LeadKart issuer, exactly the [CompanyChoiceAudienceClaim] audience (an access or impersonation
// token is refused), not expired (no leeway: this server issues and checks it), and a subject,
// a stamp and at least one offered membership. Every failure is [ErrInvalidToken].
func (i *Issuer) VerifyCompanyChoice(token string) (CompanyChoiceClaims, error) {
	parser := jwtv5.NewParser(
		jwtv5.WithValidMethods([]string{"HS256"}),
		jwtv5.WithTimeFunc(i.now),
		jwtv5.WithIssuer(IssuerClaim),
		jwtv5.WithExpirationRequired(),
	)
	var claims CompanyChoiceClaims
	if _, err := parser.ParseWithClaims(token, &claims, i.keyFor); err != nil {
		return CompanyChoiceClaims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != CompanyChoiceAudienceClaim {
		return CompanyChoiceClaims{}, fmt.Errorf("%w: unexpected audience %v", ErrInvalidToken, claims.Audience)
	}
	if claims.Subject == "" || claims.Stamp == "" || len(claims.Offered) == 0 {
		return CompanyChoiceClaims{}, fmt.Errorf("%w: company choice without its person, stamp or companies", ErrInvalidToken)
	}
	return claims, nil
}
