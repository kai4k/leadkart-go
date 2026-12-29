// Package refreshtoken defines the RefreshTokenFamily aggregate — session
// lifecycle per RFC 9700 §4.13 (refresh-token rotation + reuse detection).
//
// Architectural context (per LeadKart .NET `security.md` + Auth0/Okta canon):
//
// A Family is a chain of opaque refresh tokens issued to one device session
// for one (Person, Tenant) pair. Each rotation:
//  1. Client presents the current token (hash matches stored).
//  2. Server marks current as consumed, generates a new opaque token.
//  3. Returns new token to client; subsequent calls use the new token.
//
// **Reuse detection** — the security-load-bearing feature. If a previously
// CONSUMED token is presented (e.g. an attacker stole a token, used it once,
// then the legitimate user retried with the now-stale token), the entire
// family is REVOKED. Both attacker AND legitimate user are forced to re-auth.
// This catches replay attacks within the absolute-lifetime window without
// per-token blacklist tracking.
//
// Family is NOT tenant-scoped — refresh tokens are session-management
// infrastructure (Auth0/Okta/Stripe convention). The TenantID is carried as
// a data column for context propagation; cross-tenant lookup of "which
// family does this hash belong to?" is the foundational read pattern.
package refreshtoken

import (
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// FamilyID is the per-family primary key (UUIDv7).
type FamilyID string

// IsZero reports whether the ID is unset.
func (i FamilyID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i FamilyID) String() string { return string(i) }

// ----- Sentinel errors ------------------------------------------------------

// ErrUnknownToken is returned by [Family.Rotate] when the presented hash
// matches no token in the family — typical cause is a token from a
// different family being presented (operator error or active attack).
var ErrUnknownToken = errs.New(errs.KindUnauthenticated, "refreshtoken", "token not found in family")

// ErrReuseDetected is returned by [Family.Rotate] when a CONSUMED token is
// presented — the family is automatically revoked as a side effect (RFC
// 9700 §4.13 mandates this).
var ErrReuseDetected = errs.New(errs.KindUnauthenticated, "refreshtoken", "token reuse detected")

// ErrRevoked is returned when rotation is attempted on a revoked family.
var ErrRevoked = errs.New(errs.KindUnauthenticated, "refreshtoken", "family is revoked")

// ErrExpired is returned when the presented token has passed its own expiry.
var ErrExpired = errs.New(errs.KindUnauthenticated, "refreshtoken", "token expired")

// ErrSessionExpired is returned when the family is older than its absolute
// lifetime ([RotationParams.AbsoluteTTL], counted from the family's creation): no
// rotation, however recent the last one, extends a session past it. The family is
// revoked with [RevokeReasonAbsoluteTTL] as a side effect.
var ErrSessionExpired = errs.New(errs.KindUnauthenticated, "refreshtoken", "session reached its absolute lifetime")

// ErrSessionReplaced accompanies [ErrRevoked] (both match errors.Is) when the family
// was revoked because another session of its person replaced it: a sign-in on another device
// (one device at a time, owner decision 2026-11-29; reason [RevokeReasonSessionReplaced]) or a
// company switch ([RevokeReasonCompanySwitched]); see [Family.WasReplaced]. The refresh answer
// names it, so the device that was signed out can say why.
var ErrSessionReplaced = errs.New(errs.KindUnauthenticated, "refreshtoken", "the person signed in on another device")

// RevokeReasonSessionReplaced is the revocation reason of a family whose person signed
// in on another device: the newer sign-in is the person's one session.
const RevokeReasonSessionReplaced = "session_replaced"

// RevokeReasonCompanySwitched is the revocation reason of the families a company switch ends (ADR
// 0079): the person moved their one session to another of their companies.
const RevokeReasonCompanySwitched = "company_switched"

// RevokeReasonAbsoluteTTL is the revocation reason of a family that outlived its
// absolute lifetime.
const RevokeReasonAbsoluteTTL = "absolute_ttl"

// RevokeReasonIdleTimeout is the revocation reason of a family whose current token
// expired unused: the session was idle for longer than Refresh.SlidingTTL.
const RevokeReasonIdleTimeout = "idle_timeout"

// RevokeReasonReuseAfterExpiry is the revocation reason when an already CONSUMED
// token is presented after the family reached its absolute lifetime. It is reuse (a
// stolen old token) and is reported as such to the SIEM, with a reason of its own so
// the late presentation stays distinguishable from reuse inside the lifetime.
const RevokeReasonReuseAfterExpiry = "reuse_after_expiry"

// ----- Family aggregate -----------------------------------------------------

// Family is the aggregate root.
//
// Tokens are stored in chain order; index 0 is generation 0 (the first
// issued token). The CURRENT token is the LAST entry whose ConsumedAt is
// zero — there is exactly one such token at any time on a non-revoked
// family.
type Family struct {
	id           FamilyID
	personID     person.ID
	tenantID     tenancy.ID
	deviceLabel  string
	createdAt    time.Time
	lastUsedAt   time.Time
	revokedAt    time.Time
	revokeReason string
	// signedInAt is when the person signed in: createdAt, or for a company switch the time carried
	// from the session it moved from. The absolute lifetime is counted from it.
	signedInAt time.Time
	// mfaAt is when the sign-in that opened this session gave its second factor (zero: none);
	// stepUpAt is the session's last step-up (zero: none). Production lane Tasks 14 and 15.
	mfaAt    time.Time
	stepUpAt time.Time
	// proven are the memberships whose password the sign-in that opened this session proved (or
	// the session it was switched from), each with its login's stamp then (ADR 0079 amendment,
	// 2026-12-09): a company switch goes to one of them only, while that stamp is unchanged.
	proven []Proof
	tokens []Token
	events []Event
}

// Proof is one membership whose password a sign-in proved, and the security stamp its login had
// then (carried as strings, like person.SessionCompany, so this package imports neither).
type Proof struct {
	MembershipID string
	Stamp        string
}

// NewFamily creates a new family with one token at generation 0 and no proven memberships
// ([NewFamilyWithProof]).
//
// firstHash is the SHA-256 hex of the opaque token string the auth adapter
// just generated; ttl is the per-token TTL (typically 14 days = 14*24*time.Hour).
//
// Returns [ErrInvalid] (wrapped) on invariant violation. Emits
// [FamilyCreatedEvent].
func NewFamily(
	id FamilyID,
	firstTokenID TokenID,
	personID person.ID,
	tenantID tenancy.ID,
	deviceLabel string,
	firstHash TokenHash,
	ttl time.Duration,
	now time.Time,
) (*Family, error) {
	return NewFamilyWithProof(id, firstTokenID, personID, tenantID, deviceLabel, firstHash, ttl, nil, now)
}

// NewFamilyWithProof is [NewFamily] for a sign-in that proved the passwords of proven (the
// session's own membership among them): the session may switch to any of them while its stamp is
// unchanged ([Family.Proves]). Every proof needs its membership and stamp.
func NewFamilyWithProof(
	id FamilyID,
	firstTokenID TokenID,
	personID person.ID,
	tenantID tenancy.ID,
	deviceLabel string,
	firstHash TokenHash,
	ttl time.Duration,
	proven []Proof,
	now time.Time,
) (*Family, error) {
	if id.IsZero() {
		return nil, fmt.Errorf("%w: family id required", ErrInvalid)
	}
	if firstTokenID == "" {
		return nil, fmt.Errorf("%w: first token id required", ErrInvalid)
	}
	for _, p := range proven {
		if p.MembershipID == "" || p.Stamp == "" {
			return nil, fmt.Errorf("%w: a proof names its membership and stamp", ErrInvalid)
		}
	}
	if personID.IsZero() {
		return nil, fmt.Errorf("%w: person id required", ErrInvalid)
	}
	if tenantID.IsZero() {
		return nil, fmt.Errorf("%w: tenant id required", ErrInvalid)
	}
	if strings.TrimSpace(deviceLabel) == "" {
		return nil, fmt.Errorf("%w: device label required", ErrInvalid)
	}
	if firstHash.IsZero() {
		return nil, fmt.Errorf("%w: token hash required", ErrInvalid)
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("%w: ttl must be positive (got %v)", ErrInvalid, ttl)
	}

	now = now.UTC()
	first := Token{
		id:         firstTokenID,
		hash:       firstHash,
		generation: 0,
		issuedAt:   now,
		expiresAt:  now.Add(ttl),
	}
	f := &Family{
		id:          id,
		personID:    personID,
		tenantID:    tenantID,
		deviceLabel: strings.TrimSpace(deviceLabel),
		createdAt:   now,
		lastUsedAt:  now,
		signedInAt:  now,
		proven:      append([]Proof(nil), proven...),
		tokens:      []Token{first},
	}
	f.recordEvent(FamilyCreatedEvent{
		FamilyID:    id,
		PersonID:    personID,
		TenantID:    tenantID,
		DeviceLabel: f.deviceLabel,
		At:          now,
	})
	return f, nil
}

// FamilySnapshot is the persistence DTO consumed by [UnmarshalFromDB].
type FamilySnapshot struct {
	ID           FamilyID
	PersonID     person.ID
	TenantID     tenancy.ID
	DeviceLabel  string
	CreatedAt    time.Time
	LastUsedAt   time.Time
	RevokedAt    time.Time
	RevokeReason string
	Proven       []Proof
	SignedInAt   time.Time
	MfaAt        time.Time
	StepUpAt     time.Time
	Tokens       []TokenSnapshot
}

// UnmarshalFromDB re-hydrates a Family from persistence. Repository-only
// path; does NOT re-validate (TDL canon).
func UnmarshalFromDB(s FamilySnapshot) *Family {
	f := &Family{
		id:           s.ID,
		personID:     s.PersonID,
		tenantID:     s.TenantID,
		deviceLabel:  s.DeviceLabel,
		createdAt:    s.CreatedAt,
		lastUsedAt:   s.LastUsedAt,
		revokedAt:    s.RevokedAt,
		revokeReason: s.RevokeReason,
		proven:       append([]Proof(nil), s.Proven...),
		signedInAt:   s.SignedInAt,
		mfaAt:        s.MfaAt,
		stepUpAt:     s.StepUpAt,
		tokens:       make([]Token, len(s.Tokens)),
	}
	for i, ts := range s.Tokens {
		f.tokens[i] = Token{
			id:           ts.ID,
			hash:         ts.Hash,
			generation:   ts.Generation,
			issuedAt:     ts.IssuedAt,
			expiresAt:    ts.ExpiresAt,
			consumedAt:   ts.ConsumedAt,
			replacedByID: ts.ReplacedByID,

			consumedClient: ts.ConsumedClient,
			graceReplays:   ts.GraceReplays,
		}
	}
	return f
}

// ----- Getters --------------------------------------------------------------

// ID returns the family primary key.
func (f *Family) ID() FamilyID { return f.id }

// PersonID returns the FK to [person.Person].
func (f *Family) PersonID() person.ID { return f.personID }

// TenantID returns the active tenant context for this session.
func (f *Family) TenantID() tenancy.ID { return f.tenantID }

// DeviceLabel returns the human-readable session label.
func (f *Family) DeviceLabel() string { return f.deviceLabel }

// CreatedAt returns when the family was first issued.
func (f *Family) CreatedAt() time.Time { return f.createdAt }

// LastUsedAt returns the most recent rotation timestamp.
func (f *Family) LastUsedAt() time.Time { return f.lastUsedAt }

// Proven returns a copy of the memberships the session's sign-in proved, with their stamps then.
func (f *Family) Proven() []Proof { return append([]Proof(nil), f.proven...) }

// Proves reports whether the session's sign-in proved membershipID's password and its login's
// stamp is still stamp (a reset, a new temporary password or any other rotation since makes the
// proof stale: the person signs in again).
func (f *Family) Proves(membershipID, stamp string) bool {
	for _, p := range f.proven {
		if p.MembershipID == membershipID {
			return stamp != "" && p.Stamp == stamp
		}
	}
	return false
}

// IsRevoked reports whether the family has been revoked (for any reason).
func (f *Family) IsRevoked() bool { return !f.revokedAt.IsZero() }

// RevokedAt returns the revocation timestamp; zero if not revoked.
func (f *Family) RevokedAt() time.Time { return f.revokedAt }

// RevokeReason returns the reason recorded at revocation; empty if active.
func (f *Family) RevokeReason() string { return f.revokeReason }

// WasReplaced reports whether another session of the person ended this one: a sign-in on another
// device ([RevokeReasonSessionReplaced]) or a company switch ([RevokeReasonCompanySwitched], ADR
// 0079). Its refresh answers [ErrSessionReplaced], the reason authn gives its access token.
func (f *Family) WasReplaced() bool {
	return f.IsRevoked() && (f.revokeReason == RevokeReasonSessionReplaced || f.revokeReason == RevokeReasonCompanySwitched)
}

// CurrentToken returns the un-consumed, un-expired token at the chain head,
// or nil if the family has no current token (revoked, or all consumed).
func (f *Family) CurrentToken() *Token {
	for i := len(f.tokens) - 1; i >= 0; i-- {
		if !f.tokens[i].IsConsumed() {
			t := f.tokens[i]
			return &t
		}
	}
	return nil
}

// AllTokens returns the full chain in generation order. Repository uses
// this to persist the family state.
func (f *Family) AllTokens() []Token {
	out := make([]Token, len(f.tokens))
	copy(out, f.tokens)
	return out
}

// ----- State transitions ----------------------------------------------------

// RotationOutcome distinguishes a fresh rotation from an idempotent replay.
type RotationOutcome int

const (
	// RotationIssued means the presented token was consumed and a successor appended.
	RotationIssued RotationOutcome = iota + 1
	// RotationGraceReplay means the presented token was consumed at most the grace
	// window ago by the SAME client, its successor is still the unconsumed chain
	// head, and fewer than [MaxGraceReplays] replays were already honoured: the
	// replay counter of the consumed token moved, nothing else.
	RotationGraceReplay
	// RotationRefusedOtherClient is returned WITH [ErrReuseDetected] when the token
	// was inside its grace window but presented by a client other than the one that
	// consumed it (or by an unbound one, or the consumed token has no binding: rows
	// from before the binding exist are strict).
	RotationRefusedOtherClient
	// RotationRefusedLimit is returned WITH [ErrReuseDetected] when the token was
	// inside its grace window, presented by its own client, but [MaxGraceReplays]
	// replays were already honoured.
	RotationRefusedLimit
)

// MaxGraceReplays is how many replays one consumed token honours inside its grace
// window: enough for a second and third tab and a retried request, not enough to
// ride a session by mirroring the owner's refresh cadence.
const MaxGraceReplays = 3

// Rotate is the strict rotation: no grace window, no absolute lifetime (see
// [Family.RotateWithGrace]).
func (f *Family) Rotate(presentedHash TokenHash, newHash TokenHash, nextID TokenID, ttl time.Duration, now time.Time) error {
	_, err := f.RotateWithGrace(RotationParams{Presented: presentedHash, Candidate: newHash, NextTokenID: nextID, TTL: ttl, Now: now})
	return err
}

// RotationParams is one presentation of a refresh token.
type RotationParams struct {
	// Presented is the hash of the token the client presented.
	Presented TokenHash
	// Candidate is the successor the caller derived from the presented token
	// (deterministic, so a replay derives the hash that is already stored).
	Candidate TokenHash
	// NextTokenID is the id the caller minted for the successor token.
	NextTokenID TokenID
	// TTL is the idle lifetime of a token minted by this rotation (never beyond the
	// family's absolute deadline).
	TTL time.Duration
	// AbsoluteTTL is the lifetime of the whole family counted from its creation; 0
	// disables the bound (domain tests only: the host always passes a value).
	AbsoluteTTL time.Duration
	// GraceWindow is how long after its rotation a consumed token may be presented
	// again; 0 is the strict rotation.
	GraceWindow time.Duration
	// Client is the binding (an HMAC, never an address) of the client that presents
	// the token: stored on the token when this rotation consumes it, compared on a
	// grace replay. "" is a client that cannot be told apart from any other.
	Client string
	// Now is the explicit instant: consumed-at, issued-at, last-used-at,
	// revoked-at and the grace and absolute measurements all use it.
	Now time.Time
}

// checkRotationShape refuses a rotation that cannot mint a successor.
func checkRotationShape(rp RotationParams) error {
	switch {
	case rp.Candidate.IsZero():
		return fmt.Errorf("%w: new token hash required", ErrInvalid)
	case rp.NextTokenID == "":
		return fmt.Errorf("%w: next token id required", ErrInvalid)
	case rp.TTL <= 0:
		return fmt.Errorf("%w: ttl must be positive", ErrInvalid)
	}
	return nil
}

// RotateWithGrace consumes the current token (presented by hash match) and
// appends candidateSuccessor as the next generation, or, when the presented
// token was consumed at most graceWindow ago AND its direct successor is still
// the unconsumed, unexpired chain head AND that head's hash equals
// candidateSuccessor, returns [RotationGraceReplay] with no state change and no
// event (concurrent-refresh tolerance; ADR 0068 D10). The caller derives
// candidateSuccessor deterministically from the presented token, so a replay
// produces the hash that is already stored.
//
// Errors:
//
//   - [ErrRevoked]: family already revoked. Checked FIRST: a revoked family
//     never replays, whatever the window says.
//   - [ErrUnknownToken]: presented hash matches no token in this family.
//   - [ErrReuseDetected]: presented hash matches a CONSUMED token and the grace
//     rule above does not hold (outside the window, a token two generations
//     old, a successor already used, a different candidate). The family is
//     revoked as a side effect; emits [RevokedEvent] (RFC 9700 §4.13).
//   - [ErrExpired]: presented token has passed its own expiry (the idle lifetime:
//     each token lives TTL from its issue, never past the absolute deadline). The
//     family is revoked with [RevokeReasonIdleTimeout] and the error also matches
//     [ErrSessionExpired].
//   - [ErrSessionExpired]: the family passed its absolute lifetime. A CONSUMED token
//     presented after it also matches [ErrReuseDetected] and is revoked with
//     [RevokeReasonReuseAfterExpiry].
//
// On [RotationIssued], emits [RotatedEvent].
//
// `now` is the explicit instant: the consumed-at on the old token, issued-at on
// the new token, lastUsedAt on the family and (on reuse-detect) revokedAt all
// share it, and the grace window is measured against it.
func (f *Family) RotateWithGrace(rp RotationParams) (RotationOutcome, error) {
	presentedHash, candidateSuccessor, ttl, graceWindow := rp.Presented, rp.Candidate, rp.TTL, rp.GraceWindow
	if f.IsRevoked() {
		if f.WasReplaced() {
			return 0, fmt.Errorf("%w (%w)", ErrRevoked, ErrSessionReplaced)
		}
		return 0, fmt.Errorf("%w", ErrRevoked)
	}
	if err := checkRotationShape(rp); err != nil {
		return 0, err
	}

	idx := f.findToken(presentedHash)
	if idx < 0 {
		return 0, fmt.Errorf("%w", ErrUnknownToken)
	}

	now := rp.Now.UTC()
	// The absolute lifetime binds EVERY presentation of a token of this family, a
	// grace replay included: a session that reached it is over however recently it
	// was rotated, and the family is revoked so it stays over.
	deadline := time.Time{}
	if rp.AbsoluteTTL > 0 {
		deadline = f.signedInAt.Add(rp.AbsoluteTTL)
		if now.After(deadline) {
			// An already CONSUMED token presented now is a stolen (or long-stale)
			// token, not an ordinary session end: record it as reuse so the SIEM sees
			// it, unless it is a replay the grace rule would have honoured (the same
			// client, inside the window, with budget left: a second tab at the very
			// boundary). The public answer is the same either way: the session ended.
			reason, cause := RevokeReasonAbsoluteTTL, error(nil)
			if f.tokens[idx].IsConsumed() && !f.isHonouredGraceReplay(idx, rp) {
				reason, cause = RevokeReasonReuseAfterExpiry, ErrReuseDetected
			}
			f.revokedAt = now
			f.revokeReason = reason
			f.recordEvent(RevokedEvent{
				FamilyID: f.id,
				PersonID: f.personID,
				TenantID: f.tenantID,
				Reason:   reason,
				At:       now,
			})
			if cause != nil {
				return 0, fmt.Errorf("%w (%w)", ErrSessionExpired, cause)
			}
			return 0, fmt.Errorf("%w", ErrSessionExpired)
		}
	}
	if f.tokens[idx].IsConsumed() {
		// Outside the window, two generations old, a used successor or a different
		// candidate: plain reuse. Inside the window the replay must also come from the
		// client that consumed the token and stay within the replay budget.
		var refusal RotationOutcome
		if f.isGraceCase(idx, candidateSuccessor, graceWindow, now) {
			consumed := &f.tokens[idx]
			switch {
			case consumed.consumedClient == "" || consumed.consumedClient != rp.Client:
				refusal = RotationRefusedOtherClient
			case consumed.graceReplays >= MaxGraceReplays:
				refusal = RotationRefusedLimit
			default:
				consumed.graceReplays++
				return RotationGraceReplay, nil
			}
		}
		// REUSE DETECTED — revoke entire family per RFC 9700 §4.13.
		f.revokedAt = now
		f.revokeReason = "reuse_detected"
		f.recordEvent(RevokedEvent{
			FamilyID: f.id,
			PersonID: f.personID,
			TenantID: f.tenantID,
			Reason:   "reuse_detected",
			At:       now,
		})
		return refusal, fmt.Errorf("%w", ErrReuseDetected)
	}

	if f.tokens[idx].IsExpired(now) {
		// The current token ran out before the absolute deadline: the session sat
		// idle for longer than its idle lifetime (each token lives the idle lifetime
		// from its issue, which every rotation renews). The session is over for good,
		// so the family is revoked, and the answer names itself like the absolute end.
		f.revokedAt = now
		f.revokeReason = RevokeReasonIdleTimeout
		f.recordEvent(RevokedEvent{
			FamilyID: f.id,
			PersonID: f.personID,
			TenantID: f.tenantID,
			Reason:   RevokeReasonIdleTimeout,
			At:       now,
		})
		return 0, fmt.Errorf("%w (%w: token expired at %v)", ErrSessionExpired, ErrExpired, f.tokens[idx].ExpiresAt())
	}

	// Mint next generation.
	nextID := rp.NextTokenID
	expiresAt := now.Add(ttl)
	if !deadline.IsZero() && expiresAt.After(deadline) {
		expiresAt = deadline
	}
	next := Token{
		id:         nextID,
		hash:       candidateSuccessor,
		generation: f.tokens[idx].generation + 1,
		issuedAt:   now,
		expiresAt:  expiresAt,
	}

	// Mark presented token as consumed by this client; cross-link to next.
	f.tokens[idx].consumedAt = now
	f.tokens[idx].replacedByID = nextID
	f.tokens[idx].consumedClient = rp.Client
	f.tokens[idx].graceReplays = 0

	f.tokens = append(f.tokens, next)
	f.lastUsedAt = now

	f.recordEvent(RotatedEvent{
		FamilyID:           f.id,
		PersonID:           f.personID,
		TenantID:           f.tenantID,
		ConsumedTokenID:    f.tokens[idx].id,
		NewTokenID:         nextID,
		NewTokenGeneration: next.generation,
		At:                 now,
	})
	return RotationIssued, nil
}

// isHonouredGraceReplay reports whether presenting the consumed token at idx would
// be answered as a grace replay: inside the window with an intact chain, by the
// client that consumed it, with replay budget left. The candidate is not known to
// the caller of the absolute check, so the chain test uses the head's own hash.
func (f *Family) isHonouredGraceReplay(idx int, rp RotationParams) bool {
	head := f.CurrentToken()
	if head == nil {
		return false
	}
	consumed := f.tokens[idx]
	return f.isGraceCase(idx, head.hash, rp.GraceWindow, rp.Now.UTC()) &&
		consumed.consumedClient != "" && consumed.consumedClient == rp.Client &&
		consumed.graceReplays < MaxGraceReplays
}

// isGraceCase reports whether presenting the consumed token at idx again is
// inside its grace window with an intact chain: its direct successor is the
// unconsumed chain head (not a token further down), unexpired, and the candidate is
// that head's hash. Whether the presenter may be given that successor (same client,
// replay budget left) is decided by the caller.
func (f *Family) isGraceCase(idx int, candidate TokenHash, grace time.Duration, now time.Time) bool {
	if grace <= 0 {
		return false
	}
	consumed := f.tokens[idx]
	if now.Sub(consumed.consumedAt) > grace {
		return false
	}
	head := f.CurrentToken()
	return head != nil && head.id.Equal(consumed.replacedByID) && head.hash.Equal(candidate) && !head.IsExpired(now)
}

// Revoke terminates the family (e.g. user-initiated logout or admin action).
//
// reason MUST be non-empty (audit requirement). Subsequent [Rotate] calls
// return [ErrRevoked]. Idempotent — second Revoke on already-revoked family
// is no-op.
//
// `now` is the explicit revocation instant per the clock-injection
// refactor — caller supplies the same value used for any sibling
// aggregate transitions in the operation.
func (f *Family) Revoke(reason string, now time.Time) error {
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%w: revoke reason required for audit", ErrInvalid)
	}
	if f.IsRevoked() {
		return nil
	}
	now = now.UTC()
	f.revokedAt = now
	f.revokeReason = reason
	f.recordEvent(RevokedEvent{
		FamilyID: f.id,
		PersonID: f.personID,
		TenantID: f.tenantID,
		Reason:   reason,
		At:       now,
	})
	return nil
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains recorded events.
func (f *Family) PullEvents() []Event {
	if len(f.events) == 0 {
		return nil
	}
	out := f.events
	f.events = nil
	return out
}

func (f *Family) recordEvent(e Event) {
	f.events = append(f.events, e)
}

// findToken returns the index of the token with the given hash, or -1.
func (f *Family) findToken(h TokenHash) int {
	for i, t := range f.tokens {
		if t.hash.Equal(h) {
			return i
		}
	}
	return -1
}

// RecordSecondFactor marks a session being opened as signed in with a second factor at at (its
// mfa_at; the access tokens carry amr ["pwd","otp"]). Called before the family is added.
func (f *Family) RecordSecondFactor(at time.Time) { f.mfaAt = at.UTC() }

// ContinueSignIn carries the sign-in time of the session a new one replaces on the same device (a
// company switch), so a switch does not restart the absolute lifetime. Called before the family is
// added.
func (f *Family) ContinueSignIn(at time.Time) { f.signedInAt = at.UTC() }

// SignedInAt is when the person signed in.
func (f *Family) SignedInAt() time.Time { return f.signedInAt }

// KeepStepUp carries the step-up of the session a new one replaces on the same device (a company
// switch), so a switch does not ask for a new code. Called before the family is added.
func (f *Family) KeepStepUp(at time.Time) { f.stepUpAt = at.UTC() }

// StepUp records a step-up with a second factor at now. A revoked session steps up nothing
// ([ErrRevoked]).
func (f *Family) StepUp(now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	f.stepUpAt = now.UTC()
	return nil
}

// MfaAt is when the session's sign-in gave its second factor (zero: none).
func (f *Family) MfaAt() time.Time { return f.mfaAt }

// StepUpAt is the session's last step-up (zero: none).
func (f *Family) StepUpAt() time.Time { return f.stepUpAt }
