package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// arch-test:idempotency-via-noop-on-replay — Family.Revoke transitions an active family to revoked; calling it on an already-revoked family is a documented no-op (see refreshtoken.Family godoc). Replaying the same event reaches the same terminal state.

// RevokeFamiliesOnSecurityChange is the choreographed reaction to
// Person-level security mutations: any change that rotates the
// SecurityStamp (password change, global suspend,
// email change) MUST revoke every refresh-token family for that
// Person across tenants. Plus the narrower membership left / switched-off
// cascade (ADR 0079) which only kills families bound to that (PersonID,
// TenantID) tuple.
//
// Per `security.md` "SecurityStamp rotation triggers": revoke families
// on password/email/role change + logout-all + admin password reset.
// v0.2 wires the password-change +
// globally-suspended + email-changed + membership left / switched-off
// reactions; future steps add role-change.
//
// Single responsibility: family revocation only. The companion
// [InvalidateSecurityStampCache] subscriber handles the cache
// invalidation concern independently — same events, separate
// subscriber, separate retry policy.
//
// Failure mode: must-succeed. Family revocation is server-side state
// that the rest of the system depends on (refresh-token reuse
// detection, audit, SIEM downstream subscribers). On error this
// handler RETURNS the error so the router's retry middleware re-runs
// it (DefaultRetry: 5 attempts, 200ms→5s exponential) until the DB
// confirms revocation. Idempotent — Family.Revoke is no-op on
// already-revoked families.
//
// Post-cqrs (ADR 0067): topic routing + payload decode move to the
// EventProcessor + WireAliasMarshaler; each handler is the typed
// reaction only — no event_type filter, no json.Unmarshal.
type RevokeFamiliesOnSecurityChange struct {
	families refreshtoken.Repository
	log      *slog.Logger
	now      func() time.Time
}

// NewRevokeFamiliesOnSecurityChange wires the subscriber. Depends on
// the domain interface (Cheney "accept interfaces, return structs") —
// the production wiring point passes *adapters.RefreshTokenFamilyRepository.
//
// `now` is the explicit time source per the clock-injection refactor —
// composition root wires `time.Now`. Nil → time.Now.
func NewRevokeFamiliesOnSecurityChange(
	families refreshtoken.Repository,
	log *slog.Logger,
	now func() time.Time,
) *RevokeFamiliesOnSecurityChange {
	if log == nil {
		panic("subscribers: NewRevokeFamiliesOnSecurityChange log required")
	}
	if now == nil {
		now = time.Now
	}
	return &RevokeFamiliesOnSecurityChange{
		families: families,
		log:      log,
		now:      now,
	}
}

// HandlePasswordChanged handles `identity.person_password_changed.v1`. A login is (company,
// email) (ADR 0079 amendment): the change ends the person's sessions in the login's company only;
// an event without a company (none is written any more) ends them all. Only the sessions opened
// up to the change end: one the person opened afterwards proved the new password, and the event
// may be delivered after it (the change already ended the earlier ones in its transaction).
func (h *RevokeFamiliesOnSecurityChange) HandlePasswordChanged(
	ctx context.Context, evt *integrationevents.PersonPasswordChangedV1,
) error {
	if evt.TenantID != "" {
		return h.revokeForTenantOpenedBy(ctx, evt.PersonID.String(), evt.TenantID, "password_changed", evt.OccurredAtUTC)
	}
	return h.revokeAll(ctx, evt.PersonID.String(), "password_changed")
}

// HandleGloballySuspended handles `identity.person_globally_suspended.v1`.
// Compliance/fraud bans MUST kill every refresh-token family for that
// Person across tenants — the global-suspension flag would otherwise
// leave already-issued tokens valid until expiry, defeating the lockout
// purpose. Per `security.md` SecurityStamp rotation triggers.
func (h *RevokeFamiliesOnSecurityChange) HandleGloballySuspended(
	ctx context.Context, evt *integrationevents.PersonGloballySuspendedV1,
) error {
	return h.revokeAll(ctx, evt.PersonID.String(), "globally_suspended")
}

// HandleEmailChanged handles `identity.person_email_changed.v1`. Auth0/Okta canon: every email
// change forces a re-login. A membership moved to another email (ADR 0079 amendment: the event
// names the company) ends the old person's sessions in that company only; a staff rename of the
// person ends them all.
func (h *RevokeFamiliesOnSecurityChange) HandleEmailChanged(
	ctx context.Context, evt *integrationevents.PersonEmailChangedV1,
) error {
	if evt.TenantID != "" {
		return h.revokeForTenant(ctx, evt.PersonID.String(), evt.TenantID, "email_changed")
	}
	return h.revokeAll(ctx, evt.PersonID.String(), "email_changed")
}

// HandleMembershipLeft is the narrower (PersonID, TenantID) revoke — when a member leaves a
// company (ADR 0079), only THAT tenant's families for that Person die; the Person may continue
// to operate under another company's membership.
func (h *RevokeFamiliesOnSecurityChange) HandleMembershipLeft(
	ctx context.Context, evt *integrationevents.MembershipLeftV1,
) error {
	return h.revokeForTenant(ctx, evt.PersonID.String(), evt.TenantIDClaim.String(), "membership_left")
}

// HandleMembershipSwitchedOff is the same per-(PersonID, TenantID) revoke for a member switched
// off (ADR 0079): an Inactive member cannot sign in to that company, and their sessions in any
// other company stay.
func (h *RevokeFamiliesOnSecurityChange) HandleMembershipSwitchedOff(
	ctx context.Context, evt *integrationevents.MembershipSwitchedOffV1,
) error {
	return h.revokeForTenant(ctx, evt.PersonID.String(), evt.TenantIDClaim.String(), "membership_switched_off")
}

// tenantRevokePage is how many families one pass of the tenant cascade loads and
// revokes before it asks the repository again; tenantRevokeMaxPages bounds the
// passes (50 000 sessions at the default) so a bug cannot spin the handler.
const (
	tenantRevokePage     = 500
	tenantRevokeMaxPages = 100
)

// HandleTenantSuspended handles `identity.tenant_suspended.v1`: every session of the
// suspended company's members ends (login and refresh already refuse them; this
// kills the families that exist). Access tokens already issued live out their own
// expiry (600 s); that residual is recorded in ADR 0069.
func (h *RevokeFamiliesOnSecurityChange) HandleTenantSuspended(
	ctx context.Context, evt *integrationevents.TenantSuspendedV1,
) error {
	return h.revokeAllForTenant(ctx, evt.TenantID.String(), "tenant_suspended")
}

// revokeAllForTenant revokes every active family bound to the tenant, a page at a
// time. Each family is revoked in its own UpdateByID (one family row lock at a time,
// never two: no lock-order edge with the person or membership paths). Revoked
// families leave the active list, so the loop ends when the page is empty. Idempotent
// like every cascade here: a redelivery finds nothing active, and Family.Revoke is a
// no-op on an already revoked family.
func (h *RevokeFamiliesOnSecurityChange) revokeAllForTenant(ctx context.Context, tenantID, reason string) error {
	tid := tenant.ID(tenantID)
	total := 0
	for range tenantRevokeMaxPages {
		page, err := h.families.ListActiveForTenant(ctx, tid, tenantRevokePage)
		if err != nil {
			return fmt.Errorf("subscribers: list families for tenant %s: %w", tenantID, err)
		}
		if len(page) == 0 {
			if total > 0 {
				h.log.InfoContext(ctx, "revoked families on tenant status change",
					"tenant_id", tenantID, "reason", reason, "count", total)
			}
			return nil
		}
		now := h.now()
		for _, f := range page {
			fid := f.ID()
			if err := h.families.UpdateByID(ctx, fid, func(family *refreshtoken.Family) (bool, error) {
				if family.IsRevoked() {
					return false, nil
				}
				if err := family.Revoke(reason, now); err != nil {
					return false, err
				}
				return true, nil
			}); err != nil {
				h.log.ErrorContext(ctx, "revoke family failed",
					"tenant_id", tenantID, "family_id", fid, "reason", reason, "err", err)
				return fmt.Errorf("revoke family %s: %w", fid, err)
			}
			total++
		}
	}
	// More than tenantRevokeMaxPages pages: return an error so the router retries
	// (the next delivery continues with what is left).
	return fmt.Errorf("subscribers: tenant %s still has active families after %d pages", tenantID, tenantRevokeMaxPages)
}

// revokeForTenant lists families for the Person + revokes ONLY those
// bound to the supplied TenantID. Used by the membership left / switched-off
// cascade, distinct from the broader [revokeAll] used by Person-level
// security events.
func (h *RevokeFamiliesOnSecurityChange) revokeForTenant(
	ctx context.Context, personID, tenantID, reason string,
) error {
	return h.revokeForTenantOpenedBy(ctx, personID, tenantID, reason, time.Time{})
}

// revokeForTenantOpenedBy is [revokeForTenant] limited to the families opened at or before
// openedBy (the zero time: every family).
func (h *RevokeFamiliesOnSecurityChange) revokeForTenantOpenedBy(
	ctx context.Context, personID, tenantID, reason string, openedBy time.Time,
) error {
	pid := person.ID(personID)
	actives, err := h.families.ListActiveForPerson(ctx, pid)
	if err != nil {
		return fmt.Errorf("subscribers: list families for %s: %w", personID, err)
	}
	now := h.now()
	count := 0
	for _, f := range actives {
		if f.TenantID().String() != tenantID || (!openedBy.IsZero() && f.CreatedAt().After(openedBy)) {
			continue
		}
		fid := f.ID()
		err := h.families.UpdateByID(ctx, fid, func(family *refreshtoken.Family) (bool, error) {
			if err := family.Revoke(reason, now); err != nil {
				return false, err
			}
			return true, nil
		})
		if err != nil {
			h.log.ErrorContext(ctx, "revoke family failed",
				"person_id", personID, "tenant_id", tenantID, "family_id", fid, "reason", reason, "err", err)
			return fmt.Errorf("revoke family %s: %w", fid, err)
		}
		count++
	}
	if count > 0 {
		h.log.InfoContext(ctx, "revoked tenant-scoped families on a membership change",
			"person_id", personID, "tenant_id", tenantID, "count", count)
	}
	return nil
}

// revokeAll lists every NON-revoked family for the Person + revokes
// each via the UpdateByID UpdateFn pattern. Each revoke emits a
// [refreshtoken.RevokedEvent] which the repo drains to outbox as a
// [integrationevents.RefreshTokenFamilyRevokedV1] — downstream SIEM
// + audit subscribers see the cascade.
//
// Failure mode: any non-nil return triggers Watermill retry until
// every active family is confirmed revoked. Cache invalidation is
// NOT this subscriber's concern — see [InvalidateSecurityStampCache]
// running in parallel against the same events with its own
// (opportunistic, TTL-bound) failure semantics.
//
// Idempotency: Family.Revoke is no-op on already-revoked families,
// so re-delivery of the same event (despite the inbox dedup) + any
// retry are both safe.
func (h *RevokeFamiliesOnSecurityChange) revokeAll(
	ctx context.Context, personID string, reason string,
) error {
	pid := person.ID(personID)
	actives, err := h.families.ListActiveForPerson(ctx, pid)
	if err != nil {
		return fmt.Errorf("subscribers: list families for %s: %w", personID, err)
	}
	if len(actives) == 0 {
		return nil
	}
	now := h.now()
	for _, f := range actives {
		err := h.families.UpdateByID(ctx, f.ID(), func(family *refreshtoken.Family) (bool, error) {
			if err := family.Revoke(reason, now); err != nil {
				return false, err
			}
			return true, nil
		})
		if err != nil {
			h.log.ErrorContext(ctx, "revoke family failed",
				"person_id", personID, "family_id", f.ID(), "reason", reason, "err", err)
			return fmt.Errorf("revoke family %s: %w", f.ID(), err)
		}
	}
	h.log.InfoContext(ctx, "revoked families on security change",
		"person_id", personID, "reason", reason, "count", len(actives))
	return nil
}
