package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// revokeReasonJoinedCompany is the revocation reason of the refresh families a returning
// person's new initial password ends.
const revokeReasonJoinedCompany = "joined_company"

// joiningCredentials is the one step that attaches an EXISTING person, active in no company,
// to a company (ADR 0078, re-review RR-C1 and OOS-1): POST /users reusing the person, and a
// company registration whose owner is that person. Accounts are admin-managed: the joining
// company's admin issues the password, as for a brand-new person, so a credential last set
// under another company's authority (a password a previous admin chose at a forced change,
// an initial or temporary one that admin typed) never signs in to this company. In the
// caller's transaction: the person's credential becomes the initial password's hash, a
// must-change temporary password living the configured lifetime (any pending temporary
// password is gone with it), the stamp rotates, and every refresh family of the person ends.
// The person's InitialPasswordIssuedEvent reaches the outbox (the audit; never the value).
type joiningCredentials struct {
	families refreshtoken.Repository
	ttl      time.Duration
}

// errJoiningPersonChanged means the person found by the typed address no longer has it under
// their row lock (a staff email edit committed in between): the join looks the address up again.
var errJoiningPersonChanged = errors.New("joining credentials: the person no longer has the typed address")

// returningPerson is what [lockReturning] answers: the person read again under their row lock,
// and whether they are Active in a company other than the one asking.
type returningPerson struct {
	person          *person.Person
	activeElsewhere bool
}

// lockReturning is the first write of every join of an existing person (re-review 2 RR2-M4):
// the person row lock, taken before the membership is inserted (a reactivation takes it before
// it writes the status: one lock order for every return to a company), and the person read again
// under it. One whose address is no longer addr is not attached ([errJoiningPersonChanged]); one
// active in a company by now is [ErrEmailHasActiveMembership]. Since ADR 0079 dropped the unique
// index of one Active membership per person, this row lock is what orders two racing joins of
// one person: the second waits for the first to commit and reads its Active membership.
//
// A zero addr skips both refusals: the caller already holds the person by id and asks only where
// else they are Active (a departure deciding whether the person-wide credential stays, ADR 0079
// pre-flight F1). activeElsewhere is an Active membership in a tenant other than joining.
//
// Both reads run ON THE CALLER'S TRANSACTION (re-review 3 N1): the join holds the tenant
// authority lock (POST /users) and the person row, so a read that asked the pool for a second
// connection would wait for one the requests queued on those locks hold, and the API would stall
// for every tenant (the person change guard's rule). The active memberships are read across
// tenants inside the transaction by the repository's one in-transaction read.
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
	active, err := memberships.ListActiveRefsForPersonInTx(ctx, id)
	switch {
	case err != nil:
		return returningPerson{}, fmt.Errorf("joining credentials: check active membership: %w", err)
	case !addr.IsZero() && len(active) > 0:
		return returningPerson{}, ErrEmailHasActiveMembership
	}
	out := returningPerson{person: fresh}
	for _, ref := range active {
		if ref.TenantID != joining {
			out.activeElsewhere = true
		}
	}
	return out, nil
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
