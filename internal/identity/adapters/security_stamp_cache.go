package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PersonStampReader is the interface [SecurityStampCache] requires from
// the PersonRepository. Declared here so tests can inject in-memory fakes.
type PersonStampReader interface {
	GetByID(ctx context.Context, id person.ID) (*person.Person, error)
}

// SessionGuard is what every authenticated request checks its token against, read
// in ONE cache entry so the second check costs no second round trip: the person's
// security stamp and their one current session (one device at a time, owner decision
// 2026-11-29: the refresh-token family of the last sign-in; "" before the first).
type SessionGuard struct {
	Stamp   string `json:"stamp"`
	Session string `json:"session"`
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
func NewSecurityStampCache(hybrid *cache.HybridCache, persons PersonStampReader) *SecurityStampCache {
	if hybrid == nil {
		panic("adapters: NewSecurityStampCache hybrid cache required")
	}
	if persons == nil {
		panic("adapters: NewSecurityStampCache persons reader required")
	}
	facade := cache.NewFacade[person.ID, SessionGuard](
		hybrid,
		"identity.session_guard",
		securityStampKey,
		func(ctx context.Context, id person.ID) (SessionGuard, error) {
			p, err := persons.GetByID(ctx, id)
			if err != nil {
				return SessionGuard{}, err
			}
			return SessionGuard{Stamp: p.SecurityStamp().String(), Session: p.CurrentSession().String()}, nil
		},
		cache.WithTTL(cache.SecurityStampTTL()),
		cache.WithOmitL1(),
	)
	return &SecurityStampCache{facade: facade}
}

// securityStampKey produces the Redis key, namespaced under `identity:`. The key
// names the value's shape (a [SessionGuard]), so an entry written by an earlier build
// (a bare stamp string) is never decoded as one.
func securityStampKey(id person.ID) string {
	return fmt.Sprintf("identity:session_guard:person=%s", id)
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
}

// NewSecurityStampValidator wires the validator.
func NewSecurityStampValidator(c *SecurityStampCache) *SecurityStampValidator {
	if c == nil {
		panic("adapters: NewSecurityStampValidator cache required")
	}
	return &SecurityStampValidator{cache: c}
}

// IsFresh reports, from ONE cached read, whether claimStamp matches the stored stamp
// and whether claimSession (the token's family_id) is the person's one current session.
// A token that names no session, or a person with none, is never current (fail closed).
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
	return stored.Stamp == claimStamp, claimSession != "" && stored.Session == claimSession, nil
}

// WithImpersonationSessions gives the validator the impersonation session store
// (the same one the session commands use) so it can vouch for impersonation
// tokens. Without it no impersonation token is live.
func (v *SecurityStampValidator) WithImpersonationSessions(s impersonation.Store) *SecurityStampValidator {
	v.sessions = s
	return v
}

// IsSessionLive reports whether the impersonation session is alive: present in
// the store (an expired session reads as absent), the operator's own, and aimed
// at tenantID. The store is process-local, so this is one mutex-guarded map read
// and no network or database I/O; there is no second cache to invalidate.
// Implements [authn.SessionValidator].
func (v *SecurityStampValidator) IsSessionLive(ctx context.Context, sessionID, operatorID string, tenantID tenant.ID) (bool, error) {
	if v.sessions == nil || sessionID == "" {
		return false, nil
	}
	sess, err := v.sessions.Get(ctx, sessionID)
	if errors.Is(err, impersonation.ErrSessionNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("impersonation session validate: %w", err)
	}
	return sess.OperatorID() == operatorID && sess.TargetTenantID() == tenantID.String(), nil
}
