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

// Landing is one chunk's ledger steps: the source keys its landed rows claim (key → record id: the
// created, incomplete rows), which of those keys landed incomplete (the inbox rows a claim resolves
// read how their record landed), and its to-fix rows to hold in the Import inbox. [LandingOf] builds it.
type Landing struct {
	Claims     map[string]string
	Incomplete map[string]bool
	Holds      []Held
}

// LandingOf is the landing of a chunk's judged rows: every created or incomplete row claims its key
// with its record, and holds are the chunk's to-fix rows as the kind built them (none on a retry).
func LandingOf(rows []Landed, holds []Held) Landing {
	l := Landing{Claims: map[string]string{}, Holds: holds}
	for _, r := range rows {
		switch r.State {
		case StateIncomplete:
			if l.Incomplete == nil {
				l.Incomplete = map[string]bool{}
			}
			l.Incomplete[r.SourceKey] = true
			l.Claims[r.SourceKey] = r.ID
		case StateCreated:
			l.Claims[r.SourceKey] = r.ID
		}
	}
	return l
}

// Ledger is the imports module's store (source keys and the Import inbox) as every per-row kind
// sees it, bound in cmd/internal/bridges (one instance, built in cmd/api). Every method joins the
// transaction on ctx, the chunk's (ADR 0072): a commit's records, its claims and its held rows
// commit or roll back together. Land refuses to run without one.
type Ledger interface {
	// Known answers the keys of kind an import has claimed, among keys.
	Known(ctx context.Context, tenantID tenancy.ID, kind Kind, keys []string) (map[string]Known, error)
	// Land runs a commit's ledger steps, once per chunk, in this order (ADR 0081):
	//
	//  1. it claims l.Claims as landed by importID and resolves the open inbox rows of those keys
	//     (rows earlier imports held) with their record; a key already claimed is [ErrConflict] and
	//     the caller's transaction rolls back whole;
	//  2. it then holds l.Holds, so the chunk's own to-fix rows of a landed key (a duplicate in the
	//     workbook) stay open: they are never resolved with another row's record.
	//
	// It answers how many held rows are new to the inbox. A row whose open twin (same kind, key and
	// payload) is held already refreshes that twin's reasons and last import instead and is not new:
	// the import that first held it still counts it (pre-flight m19).
	Land(ctx context.Context, tenantID tenancy.ID, importID uuid.UUID, kind Kind, actor Actor, l Landing) (held int, err error)
}
