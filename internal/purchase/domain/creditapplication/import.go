package creditapplication

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ImportReader reads what one opening-balances import's opening payables owe now (apply credit 3): the credits and the
// open bills of the import, as [settlement.ImportDocument]s. It joins the caller's transaction, so a write reads a
// supplier under that supplier's money lock. An import the company has no opening payable of is
// [settlement.ErrImportNotFound].
type ImportReader interface {
	// ImportDocuments reads every supplier of the import.
	ImportDocuments(ctx context.Context, tid tenant.ID, importID string) ([]settlement.ImportDocument, error)
	// ImportPartyDocuments reads one supplier's documents of the import (none when it has no credit or open bill).
	ImportPartyDocuments(ctx context.Context, tid tenant.ID, importID, supplierID string) ([]settlement.ImportDocument, error)
}
