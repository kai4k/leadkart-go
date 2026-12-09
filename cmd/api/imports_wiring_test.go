package main

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The composition root builds the one bulkimport.Ledger the per-row kinds' routes take (ADR 0081),
// over the imports module's LandRows: it fails closed outside a chunk's transaction.
func TestImportLedger_IsWiredFromTheImportsApp(t *testing.T) {
	t.Parallel()
	var c serverConfig
	withImports(buildImportsApp(nil, time.Now))(&c)
	if c.importLedger == nil {
		t.Fatal("withImports left the import ledger unset")
	}
	n, err := c.importLedger.Land(t.Context(), tenancy.ID(uuid.NewString()), uuid.New(), bulkimport.KindSuppliers,
		bulkimport.Actor{MembershipID: uuid.New()}, bulkimport.Landing{Holds: []bulkimport.Held{{SourceKey: "S1",
			Payload: json.RawMessage(`{"source_key":"S1"}`), Reasons: []bulkimport.Reason{{Code: "invalid"}}}}})
	if !errors.Is(err, pg.ErrNoActiveTx) || n != 0 {
		t.Fatalf("Land = %d, %v; want 0, pg.ErrNoActiveTx", n, err)
	}
}
