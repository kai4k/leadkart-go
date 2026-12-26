package adapters

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// PersonStampReader reads a person's [SessionGuard] on a cache miss ([LoginRepository]).
// Declared here so tests can inject in-memory fakes. A person who is gone is
// [person.ErrNotFound].
type PersonStampReader interface {
	GetSessionGuard(ctx context.Context, id person.ID) (SessionGuard, error)
}

// SessionGuard is what every authenticated request checks its token against, read
// in ONE cache entry so the second check costs no second round trip: the person's
// current session in each company (one device per login, owner decision 2026-11-29 and
// the ADR 0079 amendment fix round 1, I1: the refresh-token family of the last sign-in to
// that company), each with the security stamp of the person's login there ("" when the
// person may not sign in, so every token of theirs is stale).
type SessionGuard struct {
	// Sessions maps each current session (family id) to its login's stamp.
	Sessions map[string]string `json:"sessions"`
	// SecondFactor: the person holds a live (confirmed, unrevoked) second factor, read in the same
	// statement (round 2 item 3), so the scope gate asks a holder for a step-up whatever their token's
	// amr says, at no second read.
	SecondFactor bool `json:"second_factor"`
}

// SecurityStampCache is the typed cache facade for the
// PersonID → [SessionGuard] hot path (every authenticated request).
// TTL: 30 s ([cache.SecurityStampTTL]) — defense-in-depth against stale
// tokens when the cascade subscriber hasn't invalidated the key yet.
type SecurityStampCache struct {
	facade *cache.Facade[person.ID, SessionGuard]
}

// NewSecurityStampCache wires the facade. Reader is consulted only on miss
// (singleflight-coalesced). L2-only ([cache.WithOmitL1]): the per-Person
// keyspace has too low an L1 hit-ratio to justify ristretto's complexity,
// and L1+L2 has an Invalidate race (L1 can refill from stale L2 before Del
// completes). Single-tier L2 is the canonical shape for security-bearing
// caches (Stripe / GitHub PAT / banking).
func NewSecurityStampCache(hybrid *cache.HybridCache, guards PersonStampReader) *SecurityStampCache {
	if hybrid == nil {
		panic("adapters: NewSecurityStampCache hybrid cache required")
	}
	if guards == nil {
		panic("adapters: NewSecurityStampCache session guard reader required")
	}
	facade := cache.NewFacade[person.ID, SessionGuard](
		hybrid,
		"identity.session_guard",
		securityStampKey,
		guards.GetSessionGuard,
		cache.WithTTL(cache.SecurityStampTTL()),
		cache.WithOmitL1(),
	)
	return &SecurityStampCache{facade: facade}
}

// securityStampKey produces the Redis key, namespaced under `identity:`. The key
// names the value's shape (a [SessionGuard]), so an entry written by an earlier build
// (a bare stamp string, or a guard without its second-factor bit) is never decoded as one.
func securityStampKey(id person.ID) cache.Key {
	return cache.PlatformKey("identity", "session_guards", "v2", fmt.Sprintf("person=%s", id))
}

// Get returns the current [SessionGuard] for the PersonID, populating from
// the read-through factory on miss.
func (c *SecurityStampCache) Get(ctx context.Context, id person.ID) (SessionGuard, error) {
	return c.facade.Get(ctx, id)
}

// Invalidate evicts the cached guard. Called after a committed write that rotated the
// stamp or started a session (the person repository) and by the cascade subscribers
// (PasswordChanged, EmailChanged, GloballySuspended, SessionStarted, ...) to close the
// eventual-consistency window.
func (c *SecurityStampCache) Invalidate(ctx context.Context, id person.ID) error {
	return c.facade.Invalidate(ctx, id)
}

// SecurityStampValidator wraps the cache for claim-vs-stored comparison.
// Consumed by the authn middleware via [authn.StampValidator].
type SecurityStampValidator struct {
	cache    *SecurityStampCache
	sessions impersonation.Store
	end      func(context.Context, string, impersonation.EndReason) (bool, error)
}

// NewSecurityStampValidator wires the validator.
func NewSecurityStampValidator(c *SecurityStampCache) *SecurityStampValidator {
	if c == nil {
		panic("adapters: NewSecurityStampValidator cache required")
	}
	return &SecurityStampValidator{cache: c}
}

// IsFresh reports, from ONE cached read, whether claimSession (the token's family_id) is
// the current session of one of the person's companies and whether claimStamp matches the
// stamp of the person's login there. A token that names no session, or a session that is
// not current, is never current nor fresh (fail closed).
// Returns (false, false, nil) for an empty personID without a lookup, and (_, _, err)
// for lookup failures (caller treats as 401 per "fail closed on auth").
func (v *SecurityStampValidator) IsFresh(
	ctx context.Context,
	personID string,
	claimStamp string,
	claimSession string,
) (stampFresh, sessionCurrent bool, err error) {
	if personID == "" {
		return false, false, nil
	}
	stored, err := v.cache.Get(ctx, person.ID(personID))
	if err != nil {
		return false, false, fmt.Errorf("security stamp validate: %w", err)
	}
	stamp, current := stored.Sessions[claimSession]
	current = current && claimSession != ""
	return current && stamp != "" && stamp == claimStamp, current, nil
}

// HoldsSecondFactor reports whether the person holds a live second factor, from the same cached guard
// IsFresh read for this request ([SessionGuard.SecondFactor], round 2 item 3): a cache hit, no database
// read. The scope gate asks it in optional mode of a token whose amr lacks the factor
// ([authn.SecondFactorHeld]).
func (v *SecurityStampValidator) HoldsSecondFactor(ctx context.Context, personID string) (bool, error) {
	if personID == "" {
		return false, nil
	}
	stored, err := v.cache.Get(ctx, person.ID(personID))
	if err != nil {
		return false, fmt.Errorf("security stamp second factor: %w", err)
	}
	return stored.SecondFactor, nil
}

// WithImpersonationSessions gives the validator the impersonation session store
// (the same one the session commands use) so it can vouch for impersonation
// tokens. Without it no impersonation token is live.
func (v *SecurityStampValidator) WithImpersonationSessions(s impersonation.Store) *SecurityStampValidator {
	v.sessions = s
	return v
}

// IsSessionLive reports whether the impersonation session is alive: present in
// the store (an expired or ended session reads as absent), the operator's own, and aimed
// at tenantID. The store is Postgres (identity.impersonation_sessions): one read by
// primary key per impersonation request, shared by every replica, with no cache to invalidate.
// Implements [authn.SessionValidator].
func (v *SecurityStampValidator) IsSessionLive(ctx context.Context, sessionID, operatorID string, tenantID tenancy.ID) (bool, error) {
	if v.sessions == nil || sessionID == "" {
		return false, nil
	}
	sess, err := v.sessions.GetByID(ctx, impersonation.ID(sessionID))
	if errors.Is(err, impersonation.ErrSessionNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("impersonation session validate: %w", err)
	}
	return sess.OperatorID() == operatorID && sess.TargetTenantID() == tenantID.String(), nil
}

// WithSessionEnder gives the validator what ends an impersonation session it found dead
// ([SecurityStampValidator.EndSession]): command.ImpersonationEnder.End, which takes the session out and
// writes its end event in one transaction (review AUD N-2, sec1 I3).
func (v *SecurityStampValidator) WithSessionEnder(end func(context.Context, string, impersonation.EndReason) (bool, error)) *SecurityStampValidator {
	v.end = end
	return v
}

// EndSession ends an impersonation session the request gate found dead because its operator's stamp
// rotated or the operator signed in elsewhere: the session is taken out of the store and its end
// written with why, once. An end that fails is logged and leaves the session to the next request (the
// gate refuses its token meanwhile) or the janitor. Implements [authn.SessionValidator].
func (v *SecurityStampValidator) EndSession(ctx context.Context, sessionID string, why string) {
	if v.end == nil || sessionID == "" {
		return
	}
	if _, err := v.end(ctx, sessionID, impersonation.EndReason(why)); err != nil {
		slog.ErrorContext(ctx, "impersonation session not ended", "session_id", sessionID, "end_reason", why, "err", err)
	}
}
