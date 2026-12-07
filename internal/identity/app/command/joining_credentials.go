package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// revokeReasonJoinedCompany is the revocation reason of the refresh families a returning
// person's new initial password ends.
const revokeReasonJoinedCompany = "joined_company"

// joiningCredentials is the one step that gives an EXISTING person who keeps no login elsewhere
// ([keepsSharedLogin]) this company's credential as they join it (ADR 0078, re-review RR-C1 and OOS-1): POST
// /users reusing the person, a company registration whose owner is that person, a reactivation and
// an activation. Accounts are admin-managed: the joining company's admin issues the password, as
// for a brand-new person, so a credential last set under another company's authority (a password a
// previous admin chose at a forced change, an initial or temporary one that admin typed) never
// signs in to this company. In the caller's transaction: the person's credential becomes the
// initial password's hash, a must-change temporary password living the configured lifetime (any
// pending temporary password is gone with it), the stamp rotates, and every refresh family of the
// person ends. The person's InitialPasswordIssuedEvent reaches the outbox (the audit; never the
// value). A person still with another company keeps the login they share with it and is never
// given one ([keepsSharedLogin]; ADR 0079, owner decision 2026-12-08): the callers ask [lockReturning] first.
type joiningCredentials struct {
	families refreshtoken.Repository
	ttl      time.Duration
}

// errJoiningPersonChanged means the person behind the typed address is not the one the join looked
// up: the person found no longer has it under their row lock (a staff email edit committed in
// between), or a concurrent join created a person with it after the lookup found none (the insert
// answered person.ErrEmailTaken). The join looks the address up again.
var errJoiningPersonChanged = errors.New("joining credentials: the person no longer has the typed address")

// returningPerson is what [lockReturning] answers: the person read again under their row lock,
// whether they keep their login, and whether they are Active in a company other than the one asking.
type returningPerson struct {
	person *person.Person
	// keepsLogin: [keepsSharedLogin] on what the lock read: the person holds a credential and is still
	// with another company. A join, a reactivation or an activation then issues no password.
	keepsLogin bool
	// activeElsewhere: an Active membership in another company, where the person signs in. Only a
	// departure asks it (whether the person-wide temporary password stays usable).
	activeElsewhere bool
	// current: the person's current memberships, read under the lock (a join refuses LeadKart
	// staff on them, [refuseStaff]).
	current []membership.Ref
}

// ErrStaffEmail refuses attaching a LeadKart staff email (a current member of the platform
// tenant) to a company: adding a member, an import row, a company registration (owner decision
// 2026-12-08). The refusal names the reason and nothing else about the address. Wire shape: 409
// staff_email (an import row: errors.email ["staff_email"]).
var ErrStaffEmail = errors.New("this email belongs to LeadKart staff; a company cannot add it")

// staffTenantOf is LeadKart's own tenant for a join: the actor's (authn resolves it from the
// database on every request), else read by its slug. Zero when there is none (a database not
// seeded with it). Read before the join's transaction: a read inside it would ask the pool for a
// second connection (the one-connection rule of [lockReturning]).
func staffTenantFor(ctx context.Context, tenants tenant.Repository, actor authority.Actor) (tenant.ID, error) {
	if id := actor.PlatformTenantID(); !id.IsZero() {
		return id, nil
	}
	s, err := slug.New(tenant.PlatformSlug)
	if err != nil {
		return "", fmt.Errorf("staff tenant: %w", err)
	}
	t, err := tenants.GetBySlug(ctx, s)
	switch {
	case errors.Is(err, tenant.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("staff tenant: %w", err)
	}
	return t.ID(), nil
}

// refuseStaff is [ErrStaffEmail] when a company other than LeadKart's own (staff) would attach a
// person current in it (refs). LeadKart's own tenant adds its staff as ever.
func refuseStaff(joining, staff tenant.ID, refs []membership.Ref) error {
	if staff.IsZero() || joining == staff || !membership.CurrentIn(refs, staff) {
		return nil
	}
	return ErrStaffEmail
}

// keepsSharedLogin is the one rule of a company that joins, reactivates or activates an existing person
// (owner decision 2026-12-08, review C1(a) and M9): one who holds a credential and is still with
// another company (a CURRENT membership there, Active or Inactive: [membership.CurrentElsewhere])
// keeps the login they share with it, and no company issues them another. A person with no
// credential yet (imported, never activated) gets the first one from whichever company activates
// them first; one current nowhere else gets this company's (ADR 0078 RR-C1).
func keepsSharedLogin(p *person.Person, refs []membership.Ref, joining tenant.ID) bool {
	return p.HasCredential() && membership.CurrentElsewhere(refs, joining)
}

// lockReturning is the first write of every join of an existing person (re-review 2 RR2-M4): the
// person row lock, taken before the membership is inserted (a reactivation and an activation take
// it before they write the status: one lock order for every return to a company), and the person
// read again under it. One whose address is no longer addr is not attached
// ([errJoiningPersonChanged]). keepsLogin and activeElsewhere are decided on the person's current
// memberships read under that lock. Since ADR 0079 dropped the unique index of one Active
// membership per person, this row lock is what orders two racing joins of one person: the second
// waits for the first to commit and reads its membership, so the credential is issued once.
//
// A zero addr skips the address check: the caller already holds the person by id (a reactivation,
// an activation, a departure deciding whether the person-wide credential stays, ADR 0079
// pre-flight F1).
//
// Both reads run ON THE CALLER'S TRANSACTION (re-review 3 N1): the join holds the tenant
// authority lock (POST /users) and the person row, so a read that asked the pool for a second
// connection would wait for one the requests queued on those locks hold, and the API would stall
// for every tenant (the person change guard's rule). The memberships are read across tenants
// inside the transaction by the repository's one in-transaction read.
func lockReturning(ctx context.Context, persons person.Repository, memberships membership.Repository, id person.ID, addr email.Address, joining tenant.ID) (returningPerson, error) {
	var fresh *person.Person
	err := persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		if !addr.IsZero() && !p.Email().Equal(addr) {
			return false, errJoiningPersonChanged
		}
		fresh = p
		return false, nil
	})
	switch {
	case errors.Is(err, person.ErrNotFound):
		return returningPerson{}, errJoiningPersonChanged
	case err != nil:
		return returningPerson{}, fmt.Errorf("joining credentials: lock the person: %w", err)
	}
	current, err := memberships.ListCurrentRefsForPersonInTx(ctx, id)
	if err != nil {
		return returningPerson{}, fmt.Errorf("joining credentials: read the person's companies: %w", err)
	}
	return returningPerson{person: fresh, keepsLogin: keepsSharedLogin(fresh, current, joining),
		activeElsewhere: membership.ActiveElsewhere(current, joining), current: current}, nil
}

// joinRetrying runs a join (lookup and transaction) again while the person it found moved
// away from the typed address, at most [maxGuardAttempts] times, then
// [ErrPersonMembershipsChanging].
func joinRetrying[T any](join func() (T, error)) (T, error) {
	for range maxGuardAttempts {
		out, err := join()
		if !errors.Is(err, errJoiningPersonChanged) {
			return out, err
		}
	}
	var zero T
	return zero, ErrPersonMembershipsChanging
}

// issue replaces the credential of person id with hash, issued as issue says, at now. The
// families are a constructor dependency of every caller (re-review 2 RR2-M3).
func (j joiningCredentials) issue(ctx context.Context, persons person.Repository, id person.ID, hash person.PasswordHash,
	issue person.InitialPasswordIssue, now time.Time,
) error {
	expires := temporaryPasswordExpiry(j.ttl, now)
	err := persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		return true, p.IssueInitialPassword(hash, issue, expires, now)
	})
	if err != nil {
		return fmt.Errorf("joining credentials: issue the initial password: %w", err)
	}
	if err := revokeFamilies(ctx, j.families, id, "", revokeReasonJoinedCompany, now); err != nil {
		return fmt.Errorf("joining credentials: %w", err)
	}
	return nil
}

// temporaryPasswordExpiry is the end of a temporary password issued at now: ttl, or
// [DefaultTemporaryPasswordTTL] when none is configured.
func temporaryPasswordExpiry(ttl time.Duration, now time.Time) time.Time {
	if ttl <= 0 {
		return now.Add(DefaultTemporaryPasswordTTL)
	}
	return now.Add(ttl)
}
