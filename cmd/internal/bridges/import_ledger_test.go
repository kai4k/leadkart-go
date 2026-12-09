package bridges_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Land is one part of a per-row chunk's transaction (ADR 0072, 0081): run on its own, a claim or a
// held row would commit apart from the chunk's records. Without a transaction in ctx it fails
// closed before touching the imports module.
func TestImportLedgerBridge_RefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	var ledger bulkimport.Ledger = bridges.ImportLedger{}
	n, err := ledger.Land(t.Context(), tenancy.ID(uuid.NewString()), uuid.New(), bulkimport.KindProducts,
		bulkimport.Actor{MembershipID: uuid.New()}, bulkimport.Landing{
			Claims: map[string]string{"1001": uuid.NewString()},
			Holds: []bulkimport.Held{{SourceKey: "1002", Payload: json.RawMessage(`{"source_key":"1002"}`),
				Reasons: []bulkimport.Reason{{Code: "invalid"}}}},
		})
	if !errors.Is(err, pg.ErrNoActiveTx) || n != 0 {
		t.Fatalf("Land = %d, %v, want 0, pg.ErrNoActiveTx", n, err)
	}
}
