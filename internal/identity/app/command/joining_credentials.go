package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// revokeReasonJoinedCompany is the revocation reason of the refresh families in the company a
// new initial password ends.
const revokeReasonJoinedCompany = "joined_company"

// joiningCredentials is the one step that gives a membership its company's login as the person
// joins the company (ADR 0079 amendment, 2026-12-09: a login is (company, email); ADR 0078,
// re-review RR-C1 and OOS-1): POST /users, a company registration, a reactivation and an
// activation. Accounts are admin-managed: the joining company's admin issues the password, whether
// or not the person signs in to another company, so a password known in another company never
// signs in to this one. In the caller's transaction: the membership's login becomes the initial
// password's hash, a must-change temporary password living the configured lifetime, its stamp
// rotates, and the person's refresh families in this company end. The login's
// InitialPasswordIssuedEvent reaches the outbox (the audit; never the value). The person's logins
// in other companies are untouched.
type joiningCredentials struct {
	logins   login.Repository
	families refreshtoken.Repository
	ttl      time.Duration
	newStamp func() person.SecurityStamp
}

// errJoiningPersonChanged means the person behind the typed address is not the one the join looked
// up: the person found no longer has it under their row lock (a staff email edit committed in
// between), or a concurrent join created a person with it after the lookup found none (the insert
// answered person.ErrEmailTaken). The join looks the address up again.
var errJoiningPersonChanged = errors.New("joining credentials: the person no longer has the typed address")

// returningPerson is what [lockReturning] answers: the person read again under their row lock and
// their current memberships.
type returningPerson struct {
	person *person.Person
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
func staffTenantFor(ctx context.Context, tenants tenant.Repository, actor authority.Actor) (tenancy.ID, error) {
	if id := actor.PlatformTenantID(); !id.IsZero() {
		return id, nil
	}
	s, err := slug.New(tenancy.PlatformSlug)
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
func refuseStaff(joining, staff tenancy.ID, refs []membership.Ref) error {
	if staff.IsZero() || joining == staff || !membership.CurrentIn(refs, staff) {
		return nil
	}
	return ErrStaffEmail
}

// lockReturning is the first write of every join of an existing person (re-review 2 RR2-M4): the
// person row lock, taken before the membership is inserted (a reactivation and an activation take
// it before they write the status: one lock order for every return to a company), and the person
// read again under it. One whose address is no longer addr is not attached
// ([errJoiningPersonChanged]). Since ADR 0079 dropped the unique index of one Active membership
// per person, this row lock is what orders two racing joins of one person: the second waits for
// the first to commit and reads its membership.
//
// A zero addr skips the address check: the caller already holds the person by id (a reactivation,
// an activation).
//
// Both reads run ON THE CALLER'S TRANSACTION (re-review 3 N1): the join holds the tenant
// authority lock (POST /users) and the person row, so a read that asked the pool for a second
// connection would wait for one the requests queued on those locks hold, and the API would stall
// for every tenant (the person change guard's rule). The memberships are read across tenants
// inside the transaction by the repository's one in-transaction read.
func lockReturning(ctx context.Context, persons person.Repository, memberships membership.Repository, id person.ID, addr email.Address) (returningPerson, error) {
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
	return returningPerson{person: fresh, current: current}, nil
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

// issue gives m's login hash as its initial password, issued by by (zero: no person, a company
// registration by LeadKart), at now, and ends the person's sessions in m's company. The families
// are a constructor dependency of every caller (re-review 2 RR2-M3).
func (j joiningCredentials) issue(ctx context.Context, m *membership.Membership, hash person.PasswordHash, by person.ID, now time.Time) error {
	expires := temporaryPasswordExpiry(j.ttl, now)
	err := j.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.IssueInitialPassword(hash, j.newStamp(), by, expires, now)
	})
	if err != nil {
		return fmt.Errorf("joining credentials: issue the initial password: %w", err)
	}
	if err := revokeTenantFamilies(ctx, j.families, m.PersonID(), m.TenantID(), revokeReasonJoinedCompany, now); err != nil {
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
