// Package tokenclaims is the verified access-token claim set every module's request gate reads;
// Identity's jwt issuer mints it and the authn middleware carries it on the request context.
package tokenclaims

import (
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
)

// AmrPassword and AmrOTP are the RFC 8176 method values the access token's amr claim carries.
const (
	AmrPassword = "pwd"
	AmrOTP      = "otp"
)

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

// HasSecondFactor reports whether the token's sign-in gave a second factor (amr carries otp).
func (c *Claims) HasSecondFactor() bool {
	if c == nil {
		return false
	}
	for _, m := range c.Amr {
		if m == AmrOTP {
			return true
		}
	}
	return false
}

// StepUpTime is the token's step_up_at as a time (zero when it never stepped up).
func (c *Claims) StepUpTime() time.Time {
	if c == nil || c.StepUpAt == 0 {
		return time.Time{}
	}
	return time.Unix(c.StepUpAt, 0).UTC()
}
