package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// ErrPersonMembershipsChanging means the person's active memberships kept
// changing underneath the guard for every attempt (a reactivation or
// deactivation raced each of them); nothing was changed. Wire shape: 409
// person_memberships_changing, retryable.
var ErrPersonMembershipsChanging = errors.New("person change guard: the person's memberships kept changing; retry")

// ErrWriteConflict means the change's transaction met a concurrent one in a deadlock and the
// database rolled it back (pg 40P01, fix round 1); nothing was changed. Wire shape: 409
// write_conflict, retryable.
var ErrWriteConflict = errors.New("person change guard: a concurrent change conflicted; retry")

// writeConflict marks a deadlock the database broke as [ErrWriteConflict], keeping the cause.
func writeConflict(err error) error {
	if pg.IsDeadlock(err) {
		return fmt.Errorf("%w: %w", ErrWriteConflict, err)
	}
	return err
}

// errMembershipsChanged is the internal "the set I checked is not the set that
// is committed now": the guard starts over.
var errMembershipsChanged = errors.New("person change guard: memberships changed since they were checked")

// maxGuardAttempts bounds the restart on errMembershipsChanged.
const maxGuardAttempts = 3

// PersonChangeGuard protects every tenant's last active owner from a
// person-level change (global suspension): such a change takes
// the person's ownership away in every tenant at once, and no tenant-level
// command ever sees it. Run uses ONE platform-scope transaction: it takes the
// authority lock of every tenant the person is an ACTIVE member of (in tenant id
// order, so two guards cannot wait on each other), proves authority.GuardLastOwner
// in each, and applies the change while all of them are still held, so no owner
// change in any of those tenants can land between the decision and the write.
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
func NewPersonChangeGuard(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, l login.Repository, newStamp func() person.SecurityStamp, now func() time.Time) PersonChangeGuard {
	return PersonChangeGuard{w: newAuthorityWriter("NewPersonChangeGuard", uow, lock, m, r, p, now).rotating("NewPersonChangeGuard", l, newStamp)}
}

// guardPlan is what one guarded change decides with: admit (refuses on the person's CURRENT
// memberships, Active and Inactive, before any lock; nil admits any) and platform (no tenant
// lock and no last-owner check: the change is decided by admit alone); operator (the staff
// person deciding, whom the change may reference by a foreign key) is locked in order with the
// target.
type guardPlan struct {
	admit    func(current []*membership.Membership) error
	platform bool
	operator person.ID
}

// Run applies change after guarding every tenant the person actively belongs
// to. authority.ErrLastOwnerProtected means nothing was changed.
func (g PersonChangeGuard) Run(ctx context.Context, personID person.ID, change func(ctx context.Context) error) error {
	return g.run(ctx, personID, guardPlan{}, change)
}

// guardOwners takes the authority lock of each tenant of active (ordered by tenant id) on the
// caller's transaction and refuses when the person is the last active owner of one of them.
func (g PersonChangeGuard) guardOwners(ctx context.Context, active []*membership.Membership, now time.Time) error {
	for _, m := range active {
		if err := g.w.lock.LockTenantAuthority(ctx, m.TenantID()); err != nil {
			return fmt.Errorf("authority lock: %w", err)
		}
		// Re-read under the lock: the list was taken without it.
		cur, member, err := g.w.facts.memberByID(ctx, m.TenantID(), m.ID(), now)
		if errors.Is(err, membership.ErrNotFound) {
			continue // gone since the list: lockVerifyAndChange restarts
		}
		if err != nil {
			return err
		}
		if cur.Status() != membership.StatusActive || !member.IsOwner() {
			continue
		}
		owners, err := g.w.facts.owners(ctx, m.TenantID(), now)
		if err != nil {
			return err
		}
		if err := authority.GuardLastOwner(member, owners); err != nil {
			return err
		}
	}
	return nil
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
func (g PersonChangeGuard) PrecheckCredentialChange(ctx context.Context, tenantID tenancy.ID, target memberid.ID, actor authority.Actor) (person.ID, error) {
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

// RunCredentialChange applies change to the login of member target of tenantID, decided by actor
// from inside that company (ADR 0078; ADR 0079 amendment, 2026-12-09: a login is (company,
// email), so the change touches this membership's login only and is never refused for the
// person's other companies): [PersonChangeGuard.PrecheckCredentialChange] on the token's actor,
// then, under the tenant's authority lock, [authority.Actor.MayManageCredentials] on the fresh
// actor and the member as committed, which must still be the person the precheck read (a moved
// membership restarts nothing: [ErrPersonMembershipsChanging], retryable) and Active
// ([ErrCredentialsMemberInactive]). change runs in that tenant's transaction with the member and
// the person row held (the lock order of every credential change: tenant authority, membership,
// person; a session step of the person waits on it).
func (g PersonChangeGuard) RunCredentialChange(ctx context.Context, tenantID tenancy.ID, target memberid.ID, actor authority.Actor,
	change func(ctx context.Context, actor authority.Actor, m *membership.Membership) error,
) error {
	if g.w.uow == nil {
		return errors.New("person change guard: not wired")
	}
	personID, err := g.PrecheckCredentialChange(ctx, tenantID, target, actor)
	if err != nil {
		return err
	}
	now := g.w.now()
	return writeConflict(g.w.locked(ctx, tenantID, actor, now, func(ctx context.Context, fresh authority.Actor) error {
		m, member, err := g.w.facts.memberByID(ctx, tenantID, target, now)
		if err != nil {
			return translateAuthorityWrite("credential change", err)
		}
		if m.PersonID() != personID {
			return ErrPersonMembershipsChanging
		}
		if err := fresh.MayManageCredentials(member); err != nil {
			return err
		}
		if m.Status() != membership.StatusActive {
			return ErrCredentialsMemberInactive
		}
		if err := g.w.lockPerson(ctx, personID); err != nil {
			return err
		}
		return change(ctx, fresh, m)
	}))
}

// RunStaffCredentialChange applies change to the sign-in of person personID, decided by
// LeadKart staff through the platform surface (ADR 0078): admit decides on the person's
// current memberships (whether the target is staff themself, a super user's only), and
// change runs in ONE platform-scope transaction once the person row is held and the current
// set re-read on it is the one admit decided on; otherwise the guard starts over and admit
// decides again (re-review OOS-2: a target made staff since the read is never changed by a
// non-super operator). change is given the memberships admit last decided on, so it acts on no
// other read of the person's companies; a nil admit admits any. No tenant authority lock: no company's member decides.
func (g PersonChangeGuard) RunStaffCredentialChange(ctx context.Context, personID, operator person.ID, admit func(current []*membership.Membership) error,
	change func(ctx context.Context, held []*membership.Membership) error,
) error {
	var held []*membership.Membership
	decide := func(current []*membership.Membership) error {
		held = current
		if admit == nil {
			return nil
		}
		return admit(current)
	}
	return g.run(ctx, personID, guardPlan{admit: decide, platform: true, operator: operator}, func(ctx context.Context) error {
		return change(ctx, held)
	})
}

func (g PersonChangeGuard) run(ctx context.Context, personID person.ID, plan guardPlan, change func(ctx context.Context) error) error {
	if g.w.uow == nil {
		return errors.New("person change guard: not wired") // a zero guard must never skip the check
	}
	for range maxGuardAttempts {
		err := g.runOnce(ctx, personID, plan, change)
		if !errors.Is(err, errMembershipsChanged) {
			return writeConflict(err)
		}
	}
	return ErrPersonMembershipsChanging
}

// currentMemberships lists the person's CURRENT (Active or Inactive) memberships, ordered by
// tenant.
func (g PersonChangeGuard) currentMemberships(ctx context.Context, personID person.ID) ([]*membership.Membership, error) {
	all, err := g.w.facts.memberships.ListAllForPerson(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("person change guard: list memberships: %w", err)
	}
	var current []*membership.Membership
	for _, m := range all {
		if m.Status().IsCurrent() {
			current = append(current, m)
		}
	}
	slices.SortFunc(current, func(a, b *membership.Membership) int {
		return strings.Compare(a.TenantID().String(), b.TenantID().String())
	})
	return current, nil
}

// activeOf is the Active ones of current: the tenants whose last owner the guard protects (an
// Inactive member holds no authority there).
func activeOf(current []*membership.Membership) []*membership.Membership {
	var active []*membership.Membership
	for _, m := range current {
		if m.Status() == membership.StatusActive {
			active = append(active, m)
		}
	}
	return active
}

func (g PersonChangeGuard) runOnce(ctx context.Context, personID person.ID, plan guardPlan, change func(ctx context.Context) error) error {
	now := g.w.now()
	current, err := g.currentMemberships(ctx, personID)
	if err != nil {
		return err
	}
	if plan.admit != nil {
		if err := plan.admit(current); err != nil {
			return err
		}
	}
	return g.w.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if !plan.platform {
			if err := g.guardOwners(ctx, activeOf(current), now); err != nil {
				return err
			}
		}
		return g.lockVerifyAndChange(ctx, personID, plan.operator, current, change)
	})
}

// lockVerifyAndChange runs inside the change transaction. Two persons are locked in ascending
// id order: an operator below the target is locked for reference first (one above is locked by
// the change's own foreign key), so two staff deciding on each other cannot deadlock. Ids are
// canonical lowercase uuids, whose string order is PostgreSQL's. Then it takes the person
// row, against person writers and against a new membership of theirs
// ([person.Repository.GetByIDExclusive]), re-reads the person's current memberships ON THAT TRANSACTION and applies
// the change only when they are the ones the guard decided on (the same ids, each
// in the same status).
func (g PersonChangeGuard) lockVerifyAndChange(ctx context.Context, personID, operator person.ID, guarded []*membership.Membership, change func(ctx context.Context) error) error {
	if !operator.IsZero() && operator < personID {
		if _, err := g.w.facts.persons.GetByIDForKeyShare(ctx, operator); err != nil {
			return fmt.Errorf("lock operator %s: %w", operator, err)
		}
	}
	if _, err := g.w.facts.persons.GetByIDExclusive(ctx, personID); err != nil {
		return fmt.Errorf("lock person %s: %w", personID, err)
	}
	// The tenant authority lock and the person row are held: this read must not
	// ask the pool for a second connection (see the type's comment), so it is the
	// repository's one read that runs on the caller's transaction.
	now, err := g.w.facts.memberships.ListCurrentRefsForPersonInTx(ctx, personID)
	if err != nil {
		return fmt.Errorf("person change guard: re-read memberships: %w", err)
	}
	if !sameCurrentSet(guarded, now) {
		return errMembershipsChanged
	}
	return change(ctx)
}

// sameCurrentSet reports whether the guarded memberships are exactly the current
// ones read now, each in the same status (both ordered by tenant; a person has at
// most one membership per tenant).
func sameCurrentSet(guarded []*membership.Membership, now []membership.Ref) bool {
	now = slices.Clone(now)
	slices.SortFunc(now, func(a, b membership.Ref) int {
		return strings.Compare(a.TenantID.String(), b.TenantID.String())
	})
	return slices.EqualFunc(guarded, now, func(x *membership.Membership, y membership.Ref) bool {
		return x.ID() == y.ID && x.Status() == y.Status
	})
}
