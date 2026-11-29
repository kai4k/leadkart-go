package person

import (
	"crypto/subtle"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
)

// PasswordResetTokenHash is the SHA-256 hex of the opaque reset token
// emailed to the Person. The aggregate stores ONLY the hash; the raw
// token leaves the domain via the application-layer integration event
// (PasswordResetRequestedV1) for email delivery and is never persisted.
//
// Mirrors the [refreshtoken.TokenHash] shape — same SHA-256 hex
// envelope so the two token surfaces share canonical hashing in the
// application layer.
//
// Length policy: SHA-256 hex = 64 chars. We accept 32–128 to leave
// headroom for migrating to longer-output hashes (BLAKE3, SHA-512)
// without an aggregate-method signature change.
type PasswordResetTokenHash struct {
	value string
}

const (
	resetHashMinLen = 32
	resetHashMaxLen = 128
)

// NewPasswordResetTokenHash wraps a hash string. Validates length +
// non-emptiness only — content shape (hex / base64url) is the
// hashing-side concern.
func NewPasswordResetTokenHash(raw string) (PasswordResetTokenHash, error) {
	if raw == "" {
		return PasswordResetTokenHash{}, fmt.Errorf("%w: password reset token hash empty", ErrInvalid)
	}
	if len(raw) < resetHashMinLen {
		return PasswordResetTokenHash{}, fmt.Errorf(
			"%w: reset token hash too short (got %d, want ≥%d)",
			ErrInvalid, len(raw), resetHashMinLen,
		)
	}
	if len(raw) > resetHashMaxLen {
		return PasswordResetTokenHash{}, fmt.Errorf(
			"%w: reset token hash too long (got %d, want ≤%d)",
			ErrInvalid, len(raw), resetHashMaxLen,
		)
	}
	return PasswordResetTokenHash{value: raw}, nil
}

// String returns the underlying hex.
func (h PasswordResetTokenHash) String() string { return h.value }

// IsZero reports whether the hash is the empty zero value.
func (h PasswordResetTokenHash) IsZero() bool { return h.value == "" }

// Equal performs constant-time comparison. Reset-token verification is
// a security boundary — fast equality is a timing-leak risk against
// the stored hash.
func (h PasswordResetTokenHash) Equal(other PasswordResetTokenHash) bool {
	return subtle.ConstantTimeCompare([]byte(h.value), []byte(other.value)) == 1
}

// PendingPasswordReset is the per-Person sub-state recorded by
// [Person.RequestPasswordReset]. Zero value means "no pending reset."
//
// At-most-one-pending invariant per Person: a fresh
// [Person.RequestPasswordReset] supersedes any prior pending reset
// (the new hash + expiry overwrite). This matches Auth0 / Okta /
// Microsoft Entra ID canonical password-reset semantics — the most
// recent request wins, the previous email is silently invalidated.
type PendingPasswordReset struct {
	hash           PasswordResetTokenHash
	expiresAt      time.Time
	requestedAt    time.Time
	failedAttempts int
}

// PasswordResetResendInterval is the least time between two reset emails to one
// person, however many clients ask (Supabase Auth's per-user recovery frequency,
// 60 s by default; the same shape as GoTrue's recovery_sent_at). The per-(address,
// account) rate limit in front of the route is not enough on its own: it is per
// address, and it fails open when its key map is full (ADR 0068 D11 addendum, review
// LLR-M4). A request inside the interval is answered exactly like any other (the
// route never says whether an account exists) and sends nothing; the link already sent
// stays valid.
const PasswordResetResendInterval = time.Minute

// ErrPasswordResetTooSoon is [Person.RequestPasswordReset]'s refusal of a repeat
// inside [PasswordResetResendInterval]. The request handler treats it as a silent
// success.
var ErrPasswordResetTooSoon = errs.New(errs.KindConflict, "person", "a password reset email was sent moments ago")

// IsZero reports whether no reset is pending.
func (p PendingPasswordReset) IsZero() bool { return p.hash.IsZero() }

// Hash returns the stored token hash.
func (p PendingPasswordReset) Hash() PasswordResetTokenHash { return p.hash }

// ExpiresAt returns the absolute expiry timestamp.
func (p PendingPasswordReset) ExpiresAt() time.Time { return p.expiresAt }

// RequestedAt returns when the reset was requested (its email sent); zero when it was
// not recorded.
func (p PendingPasswordReset) RequestedAt() time.Time { return p.requestedAt }

// FailedAttempts returns how many times this token was presented with a password
// that was refused (policy or breach list) without being consumed.
func (p PendingPasswordReset) FailedAttempts() int { return p.failedAttempts }
