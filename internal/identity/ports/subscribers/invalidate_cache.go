package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// SecurityStampInvalidator is the single capability this subscriber
// needs from the cache facade. Declared at the consumer (Cheney "accept
// interfaces, return structs") rather than importing the concrete
// *adapters.SecurityStampCache — keeps the subscriber decoupled from
// the cache impl, lets tests inject a fake without spinning up Redis.
type SecurityStampInvalidator interface {
	Invalidate(ctx context.Context, id person.ID) error
}

// Idempotent by noop-on-replay: cache.Invalidate is unconditional Del; replaying it 1..N times yields identical post-state. Documented in the doctrine block below ("The handler is idempotent: cache.Invalidate is unconditional Del...").

// InvalidateSecurityStampCache evicts the cached SecurityStamp for a
// Person whenever a stamp-rotation event fires
// (PasswordChanged / GloballySuspended / EmailChanged).
//
// Single responsibility: cache eviction only. Refresh-token family
// revocation runs as an INDEPENDENT subscriber
// ([RevokeFamiliesOnSecurityChange]) against the same events.
//
// The repository evicts right after its commit; this is the durable retry of
// that eviction. A failed delete would leave a revoked token accepted until the
// entry expires, so the error is returned: the router redelivers, and an event
// that still fails is dead-lettered. cache.Invalidate is an unconditional Del,
// so replay is harmless.
type InvalidateSecurityStampCache struct {
	stampCache SecurityStampInvalidator
}

// NewInvalidateSecurityStampCache wires the subscriber against the
// shared cache facade. Production passes *adapters.SecurityStampCache;
// tests pass a fake that implements [SecurityStampInvalidator].
func NewInvalidateSecurityStampCache(stampCache SecurityStampInvalidator) *InvalidateSecurityStampCache {
	if stampCache == nil {
		panic("subscribers: NewInvalidateSecurityStampCache stampCache required")
	}
	return &InvalidateSecurityStampCache{stampCache: stampCache}
}

// HandlePasswordChanged is the typed cqrs handler for
// `identity.person_password_changed.v1`.
func (h *InvalidateSecurityStampCache) HandlePasswordChanged(
	ctx context.Context, evt *integrationevents.PersonPasswordChangedV1,
) error {
	return h.invalidate(ctx, evt.PersonID.String(), "password_changed")
}

// HandleGloballySuspended handles `identity.person_globally_suspended.v1`.
func (h *InvalidateSecurityStampCache) HandleGloballySuspended(
	ctx context.Context, evt *integrationevents.PersonGloballySuspendedV1,
) error {
	return h.invalidate(ctx, evt.PersonID.String(), "globally_suspended")
}

// HandleEmailChanged handles `identity.person_email_changed.v1`: the person's guard, and, when a
// membership moved to another email (ADR 0079 amendment), the guard of the person it moved to.
func (h *InvalidateSecurityStampCache) HandleEmailChanged(
	ctx context.Context, evt *integrationevents.PersonEmailChangedV1,
) error {
	err := h.invalidate(ctx, evt.PersonID.String(), "email_changed")
	if evt.MovedToPersonID != uuid.Nil {
		err = errors.Join(err, h.invalidate(ctx, evt.MovedToPersonID.String(), "email_changed"))
	}
	return err
}

// HandleSecurityStampRotated handles `identity.person_security_stamp_rotated.v1`:
// an authority fact of one of the person's memberships changed. Evicting the
// cached stamp makes the person's old access token answer 401 stale_token on its
// very next request (not after the 30 s TTL). There is deliberately NO
// family-revocation counterpart: the session must survive so the BFF's silent
// refresh can re-mint the token from the current roles.
func (h *InvalidateSecurityStampCache) HandleSecurityStampRotated(
	ctx context.Context, evt *integrationevents.PersonSecurityStampRotatedV1,
) error {
	return h.invalidate(ctx, evt.PersonID.String(), "stamp_rotated:"+evt.Reason)
}

// HandleSessionStarted handles `identity.person_session_started.v1`: the person signed
// in and the new session is their one session (one device at a time). The person
// repository already evicted the cached guard right after the commit; this is the
// backstop that closes the window a concurrent read on another instance could have
// refilled with the old session, so the replaced device's token answers 401
// session_replaced well before the 30 s TTL. No family revocation here: the login
// revoked the other families in its own transaction.
func (h *InvalidateSecurityStampCache) HandleSessionStarted(
	ctx context.Context, evt *integrationevents.PersonSessionStartedV1,
) error {
	return h.invalidate(ctx, evt.PersonID.String(), "session_started")
}

// HandleSessionEnded handles `identity.person_session_ended.v1`: the person signed out
// of their current session. The person repository already evicted the cached guard
// right after the commit; this is the backstop against a concurrent read on another
// instance refilling it, so the signed-out token answers 401 session_replaced well
// before the 30 s TTL. No family revocation here: the sign-out revoked the family in
// its own transaction.
func (h *InvalidateSecurityStampCache) HandleSessionEnded(
	ctx context.Context, evt *integrationevents.PersonSessionEndedV1,
) error {
	return h.invalidate(ctx, evt.PersonID.String(), "session_ended")
}

// invalidate is the shared cache-eviction body.
func (h *InvalidateSecurityStampCache) invalidate(
	ctx context.Context, personID, reason string,
) error {
	if err := h.stampCache.Invalidate(ctx, person.ID(personID)); err != nil {
		return fmt.Errorf("evict session guard of person %s (%s): %w", personID, reason, err)
	}
	return nil
}
