package inbox

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrNotFound — no row of the company with that id (404).
var ErrNotFound = errors.New("inbox: not found")

// ErrOpenTwin — a change would leave two open rows of one company, kind, source key and payload (the
// open-twin unique index of imports.inbox_rows): an edit made the row the same as another open row.
var ErrOpenTwin = errors.New("inbox: an open row of the same kind, key and payload exists")

// OpenTwinError is [ErrOpenTwin] naming the open row the change would repeat (TwinID): the row to
// retry or dismiss instead.
type OpenTwinError struct {
	TwinID ID
}

func (e *OpenTwinError) Error() string { return ErrOpenTwin.Error() + ": " + e.TwinID.String() }

// Unwrap makes errors.Is(err, ErrOpenTwin) match.
func (e *OpenTwinError) Unwrap() error { return ErrOpenTwin }

// ErrVersionConflict — the row changed since the caller read it (its version moved on).
var ErrVersionConflict = errors.New("inbox: the row changed since it was read")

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
	// AddMany stores new rows (open, or resolved as already there), one statement for all of them, all of
	// one company. A row whose open twin (same company, kind, source key and fingerprint) exists
	// already is not written: the twin stays (the caller refreshes it, see ListOpenTwins). It answers
	// how many rows it wrote. The rows are written in (kind, source key, fingerprint) order, whatever the
	// order given, so two calls adding the same rows never deadlock.
	AddMany(ctx context.Context, rows ...*Row) (added int, err error)

	// ListOpenTwins returns the open rows that are twins of any of rows: the same company, kind, source
	// key and fingerprint. Served by the open-twin unique index.
	ListOpenTwins(ctx context.Context, tenantID tenancy.ID, rows []*Row) ([]*Row, error)

	// GetByID returns the row or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Row, error)

	// UpdateByID row-locks the row, runs fn and stores it when fn answers (true, nil); (false, nil)
	// is a no-op; an error rolls back. [ErrNotFound] when there is no such row; an [*OpenTwinError]
	// naming the twin when the change would leave the row an open twin of another (the change is
	// undone, the caller's transaction stays usable).
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Row) (bool, error)) error

	// UpdateByIDs row-locks the rows with any of ids (at most one chunk's worth, in id order), runs fn on
	// each and stores those it answers true for, one statement for all of them; an error rolls back.
	// An id with no row is skipped.
	UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []ID, fn func(*Row) (bool, error)) error

	// UpdateOpenByKeys row-locks the open rows of kind with any of keys, runs fn on each and stores
	// those it answers true for, one statement for all of them; an error rolls back.
	UpdateOpenByKeys(ctx context.Context, tenantID tenancy.ID, kind string, keys []string, fn func(*Row) (bool, error)) error

	// ListOpenByKeys returns the open rows of kind with any of keys.
	ListOpenByKeys(ctx context.Context, tenantID tenancy.ID, kind string, keys []string) ([]*Row, error)

	// ListOpenWaitingOn returns the open rows that wait for a parent of kind with any of keys (their
	// children, one level deep), oldest first by (created_at, id).
	ListOpenWaitingOn(ctx context.Context, tenantID tenancy.ID, kind string, keys []string) ([]*Row, error)

	// ListWaitingOn returns up to limit rows of kinds, whatever their status, that wait or waited for
	// parent (its children, one level deep), oldest first by (created_at, id).
	ListWaitingOn(ctx context.Context, tenantID tenancy.ID, parent Ref, kinds []string, limit int) ([]*Row, error)

	// CountWaitingOn counts the rows of kinds, whatever their status, that wait or waited for parent.
	CountWaitingOn(ctx context.Context, tenantID tenancy.ID, parent Ref, kinds []string) (int, error)

	// ListByFilter returns up to limit rows that match f, newest first by (created_at, id), strictly after
	// the cursor (the zero cursor is the first page).
	ListByFilter(ctx context.Context, tenantID tenancy.ID, f Filter, after pagination.Cursor, limit int) ([]*Row, error)
}
