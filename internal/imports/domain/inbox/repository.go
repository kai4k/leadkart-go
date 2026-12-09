package inbox

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no row of the company with that id (404).
var ErrNotFound = errors.New("inbox: not found")

// Filter narrows a list of rows: any of Kinds (empty: every kind), one import (the import that
// first held a row, or refreshed it last), one status (empty: every status).
type Filter struct {
	Kinds    []string
	ImportID string
	Status   Status
}

// Repository persists [Row] aggregates. Every method joins the tenant transaction on ctx (a chunk's
// commit), else opens a tenant transaction of its own. No row is ever deleted.
type Repository interface {
	// AddOrRefreshTwins stores new rows, one statement for all of them, all of one company and kind.
	// A row whose open twin (same company, kind, source key and fingerprint) is held already
	// refreshes the twin instead: its reasons, the parent it waits for, its last import, the later
	// of the two times, its version (the adapter's upsert is the one spec; the fake mirrors it). It
	// answers how many rows were added. Two concurrent calls holding one row leave one open row (the
	// open-twin unique index of imports.inbox_rows); the rows are written in (kind, source key,
	// fingerprint) order, whatever the order given, so two calls holding the same rows never
	// deadlock. rows holds no two twins.
	AddOrRefreshTwins(ctx context.Context, rows ...*Row) (added int, err error)

	// GetByID returns the row or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Row, error)

	// UpdateByID row-locks the row, runs fn and stores it when fn answers (true, nil); (false, nil)
	// is a no-op; an error rolls back. [ErrNotFound] when there is no such row.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Row) (bool, error)) error

	// UpdateOpenByKeys row-locks the open rows of kind with any of keys, runs fn on each and stores
	// those it answers true for, one statement for all of them; an error rolls back.
	UpdateOpenByKeys(ctx context.Context, tenantID tenant.ID, kind string, keys []string, fn func(*Row) (bool, error)) error

	// ListOpenByKeys returns the open rows of kind with any of keys.
	ListOpenByKeys(ctx context.Context, tenantID tenant.ID, kind string, keys []string) ([]*Row, error)

	// ListOpenWaitingOn returns the open rows that wait for parent (its children, one level deep).
	ListOpenWaitingOn(ctx context.Context, tenantID tenant.ID, parent Ref) ([]*Row, error)

	// List returns up to limit rows that match f, newest first by (created_at, id), strictly after
	// the cursor (the zero cursor is the first page).
	List(ctx context.Context, tenantID tenant.ID, f Filter, after pagination.Cursor, limit int) ([]*Row, error)
}
