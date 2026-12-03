package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrPersonMembershipsChanging means the person's active memberships kept
// changing underneath the guard for every attempt (a reactivation or
// deactivation raced each of them); nothing was changed. Wire shape: 409
// person_memberships_changing, retryable.
var ErrPersonMembershipsChanging = errors.New("person change guard: the person's memberships kept changing; retry")

// errMembershipsChanged is the internal "the set I checked is not the set that
// is committed now": the guard starts over.
var errMembershipsChanged = errors.New("person change guard: memberships changed since they were checked")

// maxGuardAttempts bounds the restart on errMembershipsChanged.
const maxGuardAttempts = 3

// PersonChangeGuard protects every tenant's last active owner from a
// person-level change (global suspension): such a change takes
// the person's ownership away in every tenant at once, and no tenant-level
// command ever sees it. Run proves, per tenant the person is an ACTIVE member
// of, under that tenant's authority lock and RLS scope, that
// authority.GuardLastOwner holds, and only then applies the change. The change
// itself runs inside the last guarded tenant's transaction (or, when the person
// has no active membership, in a transaction of its own), so the decision and
// the write cannot be separated by a concurrent owner change there.
//
// The membership list the decision starts from is read outside any lock, so the
// change transaction first takes the PERSON ROW lock (a reactivation reads the
// person first and takes the same row lock when it rotates the stamp, before it
// can commit, so it cannot commit between this guard's check and its write) and
// reads the memberships again: when the
// active set is not the one that was guarded, nothing is applied and the guard
// starts over (at most [maxGuardAttempts] times, then [ErrPersonMembershipsChanging]).
//
// One connection: from the moment a transaction is open the guard reads only
// THROUGH it. While it holds a tenant authority lock and the person row, every
// authority command of that tenant and every login of that person waits on it,
// each holding a pooled connection; a read that asked the pool for one more
// would wait for a connection none of them can release, and the API would stall
// for every tenant. The first list is read before any transaction, where a
// connection of its own is harmless.
type PersonChangeGuard struct{ w authorityWriter }

// NewPersonChangeGuard wires the guard over the same facts loader the
// membership commands use.
func NewPersonChangeGuard(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) PersonChangeGuard {
	return PersonChangeGuard{w: newAuthorityWriter("NewPersonChangeGuard", uow, lock, m, r, p, now)}
}

// guardPlan is what one guarded change decides with: the actor (zero for a change no
// member decides), admit (refuses the person's active memberships before any lock; nil
// admits any), check (runs under each active tenant's lock, with the fresh actor and
// the member as it is committed now) and platform (no tenant lock at all: the change runs
// in one platform-scope transaction, decided by admit alone).
type guardPlan struct {
	actor    authority.Actor
	admit    func(active []*membership.Membership) error
	check    func(ctx context.Context, tenantID tenant.ID, actor authority.Actor, member authority.Member) error
	platform bool
}

// Run applies change after guarding every tenant the person actively belongs
// to. authority.ErrLastOwnerProtected means nothing was changed.
func (g PersonChangeGuard) Run(ctx context.Context, personID person.ID, change func(ctx context.Context) error) error {
	return g.run(ctx, personID, guardPlan{check: g.lastOwner}, change)
}

// lastOwner is the check of [PersonChangeGuard.Run]: an active owner stays only when
// another active owner of the tenant remains.
func (g PersonChangeGuard) lastOwner(ctx context.Context, tenantID tenant.ID, _ authority.Actor, member authority.Member) error {
	if !member.IsOwner() {
		return nil
	}
	owners, err := g.w.facts.owners(ctx, tenantID, g.w.now())
	if err != nil {
		return err
	}
	return authority.GuardLastOwner(member, owners)
}

// PrecheckCredentialChange is the decision of [PersonChangeGuard.RunCredentialChange] on
// the token's actor, before any lock (review ACR-M1, ACR-M3): the target-free half of the
// policy first ([authority.Actor.MayManageCredentialsIn]: nothing about the target is
// read for a caller who may change no sign-in), then the target member is read and the
// whole policy asked, and only then is the member's status checked: a caller learns that
// the member is inactive only once they could act on them. Answers the target's person. A
// command that spends an attempt or hashes calls it first; RunCredentialChange calls it
// again and re-decides under the lock, where the person's companies are read (that read
// is the guard's runOnce's alone).
func (g PersonChangeGuard) PrecheckCredentialChange(ctx context.Context, tenantID tenant.ID, target membership.ID, actor authority.Actor) (person.ID, error) {
	if err := actor.MayManageCredentialsIn(tenantID); err != nil {
		return "", err
	}
	m, member, err := g.w.facts.memberByID(ctx, tenantID, target, g.w.now())
	if err != nil {
		return "", translateAuthorityWrite("credential change", err)
	}
	if err := actor.MayManageCredentials(member); err != nil {
		return "", err
	}
	if !member.IsActive() {
		return "", ErrCredentialsMemberInactive
	}
	return m.PersonID(), nil
}

// RunCredentialChange applies change to the sign-in of the person behind member target
// of tenantID, decided by actor from inside that company (ADR 0078):
// [PersonChangeGuard.PrecheckCredentialChange] on the token's actor, then, under the
// tenant's authority lock, [authority.Actor.MayManageCredentials] on the fresh actor and
// the member as committed. The person is active in no other company
// ([ErrNotAllowedCrossCompany]: their sign-in is that company's too, so LeadKart staff
// decide) and target is active ([ErrCredentialsMemberInactive]). change runs in that
// tenant's transaction, with the person row held and the active set re-read on it, so a
// reactivation cannot slip in between. (A person is active in one company at most:
// uq_memberships_person_active.)
func (g PersonChangeGuard) RunCredentialChange(ctx context.Context, tenantID tenant.ID, target membership.ID, actor authority.Actor,
	change func(ctx context.Context, actor authority.Actor, personID person.ID) error,
) error {
	if g.w.uow == nil {
		return errors.New("person change guard: not wired")
	}
	personID, err := g.PrecheckCredentialChange(ctx, tenantID, target, actor)
	if err != nil {
		return err
	}
	var decided authority.Actor
	plan := guardPlan{
		actor: actor,
		admit: func(active []*membership.Membership) error {
			return admitOneCompany(active, tenantID, target)
		},
		check: func(_ context.Context, _ tenant.ID, fresh authority.Actor, member authority.Member) error {
			decided = fresh
			return fresh.MayManageCredentials(member)
		},
	}
	return g.run(ctx, personID, plan, func(ctx context.Context) error { return change(ctx, decided, personID) })
}

// RunStaffCredentialChange applies change to the sign-in of person personID, decided by
// LeadKart staff through the platform surface (ADR 0078): admit decides on the person's
// active memberships (whether the target is staff themself, a super user's only), and
// change runs in ONE platform-scope transaction once the person row is held and the active
// set re-read on it is the one admit decided on; otherwise the guard starts over and admit
// decides again (re-review OOS-2: a target made staff since the read is never changed by a
// non-super operator). No tenant authority lock: no company's member decides.
func (g PersonChangeGuard) RunStaffCredentialChange(ctx context.Context, personID person.ID, admit func(active []*membership.Membership) error,
	change func(ctx context.Context) error,
) error {
	return g.run(ctx, personID, guardPlan{admit: admit, platform: true}, change)
}

// admitOneCompany: the person's active membership is target (review ACR-I2: only ACTIVE
// memberships count, as the design says; a past membership elsewhere does not make the
// person another company's). Active elsewhere is [ErrNotAllowedCrossCompany]; active
// nowhere (target inactive) is [ErrCredentialsMemberInactive].
func admitOneCompany(active []*membership.Membership, tenantID tenant.ID, target membership.ID) error {
	for _, m := range active {
		if m.TenantID() != tenantID {
			return ErrNotAllowedCrossCompany
		}
	}
	if len(active) != 1 || active[0].ID() != target {
		return ErrCredentialsMemberInactive
	}
	return nil
}

func (g PersonChangeGuard) run(ctx context.Context, personID person.ID, plan guardPlan, change func(ctx context.Context) error) error {
	if g.w.uow == nil {
		return errors.New("person change guard: not wired") // a zero guard must never skip the check
	}
	for range maxGuardAttempts {
		err := g.runOnce(ctx, personID, plan, change)
		if !errors.Is(err, errMembershipsChanged) {
			return err
		}
	}
	return ErrPersonMembershipsChanging
}

// activeMemberships lists the person's ACTIVE memberships, ordered by tenant.
func (g PersonChangeGuard) activeMemberships(ctx context.Context, personID person.ID) ([]*membership.Membership, error) {
	all, err := g.w.facts.memberships.ListAllForPerson(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("person change guard: list memberships: %w", err)
	}
	var active []*membership.Membership
	for _, m := range all {
		if m.Status() == membership.StatusActive {
			active = append(active, m)
		}
	}
	slices.SortFunc(active, func(a, b *membership.Membership) int {
		return strings.Compare(a.TenantID().String(), b.TenantID().String())
	})
	return active, nil
}

func (g PersonChangeGuard) runOnce(ctx context.Context, personID person.ID, plan guardPlan, change func(ctx context.Context) error) error {
	now := g.w.now()
	active, err := g.activeMemberships(ctx, personID)
	if err != nil {
		return err
	}
	if plan.admit != nil {
		if err := plan.admit(active); err != nil {
			return err
		}
	}
	if len(active) == 0 || plan.platform {
		return g.w.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
			return g.lockVerifyAndChange(ctx, personID, active, change)
		})
	}
	for i, m := range active {
		last := i == len(active)-1
		err := g.w.locked(ctx, m.TenantID(), plan.actor, now, func(ctx context.Context, actor authority.Actor) error {
			// Re-read under the lock: the list above was taken without it.
			cur, member, err := g.w.facts.memberByID(ctx, m.TenantID(), m.ID(), now)
			switch {
			case errors.Is(err, membership.ErrNotFound):
				// gone since the list: nothing to protect here (the re-read below restarts)
			case err != nil:
				return err
			case cur.Status() == membership.StatusActive:
				if err := plan.check(ctx, m.TenantID(), actor, member); err != nil {
					return err
				}
			}
			if last {
				return g.lockVerifyAndChange(ctx, personID, active, change)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// lockVerifyAndChange runs inside the change transaction (a tenant's, or the
// platform's when the person has no active membership): it takes the person
// row, re-reads the person's active memberships ON THAT TRANSACTION and applies
// the change only when they are the ones the guard decided on.
func (g PersonChangeGuard) lockVerifyAndChange(ctx context.Context, personID person.ID, guarded []*membership.Membership, change func(ctx context.Context) error) error {
	if err := g.w.lockPerson(ctx, personID); err != nil {
		return err
	}
	// The tenant authority lock and the person row are held: this read must not
	// ask the pool for a second connection (see the type's comment), so it is the
	// repository's one read that runs on the caller's transaction.
	now, err := g.w.facts.memberships.ListActiveRefsForPersonInTx(ctx, personID)
	if err != nil {
		return fmt.Errorf("person change guard: re-read memberships: %w", err)
	}
	if !sameActiveSet(guarded, now) {
		return errMembershipsChanged
	}
	return change(ctx)
}

// sameActiveSet reports whether the guarded memberships are exactly the active
// ones read now (both ordered by tenant; a person has at most one active
// membership per tenant).
func sameActiveSet(guarded []*membership.Membership, now []membership.ActiveRef) bool {
	now = slices.Clone(now)
	slices.SortFunc(now, func(a, b membership.ActiveRef) int {
		return strings.Compare(a.TenantID.String(), b.TenantID.String())
	})
	return slices.EqualFunc(guarded, now, func(x *membership.Membership, y membership.ActiveRef) bool { return x.ID() == y.ID })
}
