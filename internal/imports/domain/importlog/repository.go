package importlog

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no entry for the (tenant, id) pair (404). Another company's import is not found.
var ErrNotFound = errors.New("importlog: not found")

// Repository persists [Entry] aggregates. Every method joins the transaction on ctx (a tenant unit
// of work), else opens a tenant transaction of its own.
type Repository interface {
	// Add stores the first line of an import.
	Add(ctx context.Context, e *Entry) error

	// GetByID returns the entry or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Entry, error)

	// UpdateByID row-locks the entry, runs mutator and stores it when it returns (true, nil);
	// (false, nil) is a no-op; an error rolls back. [ErrNotFound] when there is no entry yet.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Entry) (bool, error)) error

	// ListByKind returns up to limit entries of the kind, newest first by (started_at, id), strictly
	// after the cursor (the zero cursor is the first page).
	ListByKind(ctx context.Context, tenantID tenant.ID, kind string, after pagination.Cursor, limit int) ([]*Entry, error)
}

// ChunkLedger is the natural-key ledger of the chunks already on a line (imports.import_chunks):
// events arrive at least once, and each chunk must count once.
type ChunkLedger interface {
	// Add records chunk c of import id and reports whether it was new; false (nothing written)
	// when the chunk id is already in the ledger.
	Add(ctx context.Context, tenantID tenant.ID, id ID, c Chunk) (bool, error)

	// ExistsChunk reports whether the chunk is in the ledger already: the inbox's apply of the chunk is
	// then done (it commits with the ledger row).
	ExistsChunk(ctx context.Context, tenantID tenant.ID, chunkID string) (bool, error)
}
