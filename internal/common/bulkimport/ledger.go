package bulkimport

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Known is a source key an import has claimed: the record it landed and the import that claimed it.
type Known struct {
	RecordID string
	ImportID uuid.UUID
}

// Held is a to-fix row as the inbox keeps it: a copy of the row's payload (its JSON as sent), its
// reasons and the parent it waits for, if any.
type Held struct {
	SourceKey  string
	Payload    json.RawMessage
	Reasons    []Reason
	WaitingFor *Ref
}

// Ledger is the imports module's store (source keys and the Import inbox) as every per-row kind
// sees it, bound in cmd/internal/bridges. Every method joins the transaction on ctx, the chunk's
// (ADR 0072): a commit's records, its claims and its held rows commit or roll back together.
// Claim and Hold refuse to run without one.
type Ledger interface {
	// Known answers the keys of kind an import has claimed, among keys.
	Known(ctx context.Context, tenantID tenancy.ID, kind Kind, keys []string) (map[string]Known, error)
	// Claim records ids (source key → record id) as landed by importID, and resolves the open
	// inbox rows of those keys with their record. A key already claimed is [ErrConflict]: the
	// caller's transaction rolls back whole.
	Claim(ctx context.Context, tenantID tenancy.ID, importID uuid.UUID, kind Kind, actor Actor, ids map[string]string) error
	// Hold keeps rows in the inbox and answers how many are new there. A row whose open twin (same
	// kind, key and payload) is already held refreshes that twin's reasons and last import instead,
	// and is not new: the import that first held it still counts it (pre-flight m19).
	Hold(ctx context.Context, tenantID tenancy.ID, importID uuid.UUID, kind Kind, actor Actor, rows []Held) (held int, err error)
}
