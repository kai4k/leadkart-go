package login

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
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
	GetByID(ctx context.Context, id membership.ID) (*Login, error)

	// GetByIDForShare returns the login read under a row SHARE lock (it waits for a credential
	// writer that is committing and blocks one that starts later until the caller's transaction
	// ends): the session step's re-check that the credential it verified is still the stored
	// one. Must run inside a unit of work; [ErrNotFound] when the membership has none.
	GetByIDForShare(ctx context.Context, id membership.ID) (*Login, error)

	// UpdateByID loads the login of owner.MembershipID under its row lock, starting from [New]
	// when the membership has none yet (the row is written on the first persist), lets updateFn
	// mutate it, persists it and drains its events, in the ambient unit of work or a transaction
	// of its own. updateFn returns (true, nil) to persist, (false, nil) for no change, (_, err)
	// to roll back. [ErrNotFound] when the membership is gone or is no longer owner.PersonID's
	// in owner.TenantID.
	UpdateByID(ctx context.Context, owner Owner, updateFn func(*Login) (bool, error)) error
}
