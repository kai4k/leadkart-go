package login

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// ErrNotFound is returned when the membership has no login (no row), or, for a write, when the
// membership is gone or no longer belongs to the owner the caller named.
var ErrNotFound = errs.New(errs.KindNotFound, "login", "login not found")

// Repository persists Login aggregates, one per membership.
//
// The table is not tenant-scoped (like identity.persons, which held the credential before the
// ADR 0079 amendment): the anonymous sign-in reads it across tenants. Adapters join the ambient
// unit of work when there is one.
type Repository interface {
	// GetByID returns the membership's login, or [ErrNotFound] when it has none.
	GetByID(ctx context.Context, id memberid.ID) (*Login, error)

	// GetByIDForShare returns the login read under a row SHARE lock (it waits for a credential
	// writer that is committing and blocks one that starts later until the caller's transaction
	// ends): the session step's re-check that the credential it verified is still the stored
	// one. Must run inside a unit of work; [ErrNotFound] when the membership has none.
	GetByIDForShare(ctx context.Context, id memberid.ID) (*Login, error)

	// UpdateByID loads the login of owner.MembershipID under its row lock, starting from [New]
	// when the membership has none yet (the row is written on the first persist), lets updateFn
	// mutate it, persists it and drains its events, in the ambient unit of work or a transaction
	// of its own. updateFn returns (true, nil) to persist, (false, nil) for no change, (_, err)
	// to roll back. [ErrNotFound] when the membership is gone or is no longer owner.PersonID's
	// in owner.TenantID.
	UpdateByID(ctx context.Context, owner Owner, updateFn func(*Login) (bool, error)) error

	AttemptCounter
}

// AttemptCounter counts one sign-in attempt on the logins it was tried on: the logins' own rows
// ([Repository]) or one known browser's rows ([DeviceCountProvider.On]). Both run one rule ([Counter]) in one
// statement shape, so the sign-in takes the same steps on either.
type AttemptCounter interface {
	// UpdateByIDsOnFailedLogins counts one failed password attempt against the login of each of ids
	// and applies the lock policy p (built by the domain, [StandardLockoutPolicy]; the statement takes no thresholds of its own), in ONE atomic statement (the rows locked in membership order,
	// the new count and lock computed from the locked rows, no read-modify-write in Go), so
	// concurrent attempts neither lose updates nor guess past a lock (ADR 0068 D12; per login
	// since fix round 1, C1). It implements exactly [Login.RegisterFailedLoginUnder]'s rule for p and
	// records each lock it sets ([AccountLockedEvent]) in the statement's own transaction. The answer has one outcome per id that has
	// a login row, with the row it found (Before); a membership with none is absent.
	UpdateByIDsOnFailedLogins(ctx context.Context, ids []memberid.ID, p LockoutPolicy, now time.Time) (map[memberid.ID]person.LockoutOutcome, error)

	// UpdateByIDOnSuccessfulLogin undoes this attempt's own count on the login of id after its
	// password verified, in ONE atomic statement that never clears a lock set by anyone else: the
	// counter is reset only when no lock is in force at now, or the lock in force is ownLock (the
	// one this attempt's registration set when it crossed the threshold; zero otherwise). Records
	// [AccountUnlockedEvent] when failures or an expired lock preceded the attempt. [ErrNotFound]
	// when the membership has no login.
	UpdateByIDOnSuccessfulLogin(ctx context.Context, id memberid.ID, now, ownLock time.Time) (person.LockoutClear, error)

	// UpdateByIDOnAcceptedElsewhere undoes the count the attempt registered at at (registered, the
	// outcome [Repository.UpdateByIDsOnFailedLogins] answered) on the login of id, because another
	// login of the person accepted the password (ADR 0079 amendment fix round 2), in ONE atomic
	// statement implementing exactly [Login.RevertFailedLogin]: the row back to registered.Before
	// when it is still what the attempt wrote, else this attempt's one count off; a lock this
	// attempt set lifted (recording [AccountUnlockedEvent] at now, the time of the lift), anyone else's kept.
	// [ErrNotFound] (nothing changed) when the membership has no login.
	UpdateByIDOnAcceptedElsewhere(ctx context.Context, id memberid.ID, registered person.LockoutOutcome, at, now time.Time) error
}
