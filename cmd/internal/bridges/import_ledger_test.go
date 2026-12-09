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

// Claim and Hold are one part of a per-row chunk's transaction (ADR 0072, 0081): run on their own,
// a claim or a held row would commit apart from the chunk's records. Without a transaction in ctx
// they fail closed before touching the imports module.
func TestImportLedgerBridge_RefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	var ledger bulkimport.Ledger = bridges.ImportLedger{}
	tid, imp := tenancy.ID(uuid.NewString()), uuid.New()
	by := bulkimport.Actor{MembershipID: uuid.New()}

	err := ledger.Claim(t.Context(), tid, imp, bulkimport.KindProducts, by, map[string]string{"1001": uuid.NewString()})
	if !errors.Is(err, pg.ErrNoActiveTx) {
		t.Fatalf("Claim = %v, want pg.ErrNoActiveTx", err)
	}
	n, err := ledger.Hold(t.Context(), tid, imp, bulkimport.KindProducts, by,
		[]bulkimport.Held{{SourceKey: "1001", Payload: json.RawMessage(`{"source_key":"1001"}`), Reasons: []bulkimport.Reason{{Code: "invalid"}}}})
	if !errors.Is(err, pg.ErrNoActiveTx) || n != 0 {
		t.Fatalf("Hold = %d, %v, want 0, pg.ErrNoActiveTx", n, err)
	}
}
