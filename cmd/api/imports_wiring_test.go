package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The composition root builds the one bulkimport.Ledger the per-row kinds take (ADR 0081), over the
// imports module's LandRows: it fails closed outside a chunk's transaction.
func TestImportDeps_TheLedgerIsWiredFromTheImportsApp(t *testing.T) {
	t.Parallel()
	ledger := importLedger(buildImportsApp(nil, time.Now))
	n, err := ledger.Land(t.Context(), tenancy.ID(uuid.NewString()), uuid.New(), bulkimport.KindSuppliers,
		bulkimport.Actor{MembershipID: uuid.New()}, bulkimport.Landing{Holds: []bulkimport.Held{{SourceKey: "S1",
			Payload: json.RawMessage(`{"source_key":"S1"}`), Reasons: []bulkimport.Reason{{Code: "invalid"}}}}})
	if !errors.Is(err, pg.ErrNoActiveTx) || n != 0 {
		t.Fatalf("Land = %d, %v; want 0, pg.ErrNoActiveTx", n, err)
	}
}

// The ledger a module's app builder takes in importDeps is the one its bulk route lands through: the
// supplier import reads the claimed keys from it.
func TestImportDeps_TheLedgerReachesTheSupplierImport(t *testing.T) {
	t.Parallel()
	ledger := &refusingLedger{}
	app := buildPurchaseApp(nil, time.Now, importDeps{Ledger: ledger, Budget: allowEveryChunk{}})
	_, err := app.Commands.ImportSuppliers.Handle(t.Context(), purchasecommand.ImportSuppliersCommand{
		TenantID: tenant.ID(uuid.NewString()),
		Actor:    bulkimport.Actor{MembershipID: uuid.New()},
		Request: bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{DryRun: true, ImportID: uuid.New(),
			Rows: []purchasecommand.ImportSupplierRow{{Key: "S1", Name: "Medisun Labs"}}}})
	if !errors.Is(err, errLedgerRead) || ledger.reads != 1 {
		t.Fatalf("Handle = %v after %d ledger reads; want the importDeps ledger read once", err, ledger.reads)
	}
}

// A zero importDeps (a fixture that imports nothing) leaves the supplier import unwired: building
// Purchase needs no ledger (NewImportSuppliersHandler would refuse a nil one).
func TestImportDeps_ZeroLeavesTheSupplierImportUnwired(t *testing.T) {
	t.Parallel()
	if app := buildPurchaseApp(nil, time.Now, importDeps{}); app.Now == nil {
		t.Fatal("buildPurchaseApp with a zero importDeps left Purchase unwired")
	}
}

var errLedgerRead = errors.New("the importDeps ledger was read")

// refusingLedger answers every read with errLedgerRead, so a caller that reached it says so.
type refusingLedger struct{ reads int }

func (l *refusingLedger) Known(context.Context, tenancy.ID, bulkimport.Kind, []string) (map[string]bulkimport.Known, error) {
	l.reads++
	return nil, errLedgerRead
}

func (l *refusingLedger) Land(context.Context, tenancy.ID, uuid.UUID, bulkimport.Kind, bulkimport.Actor, bulkimport.Landing) (int, error) {
	return 0, errLedgerRead
}

type allowEveryChunk struct{}

func (allowEveryChunk) Allow(string) (bool, time.Duration) { return true, 0 }

// The Import inbox's retry is wired only once every per-row kind's handler is built (main, after
// Purchase, Inventory and Orders): buildImportsApp leaves it out, so a fixture serving the imports
// module without the kinds never mounts the retry route.
func TestImportsApp_TheRetryIsWiredWithTheKindsHandlers(t *testing.T) {
	t.Parallel()
	a := buildImportsApp(nil, time.Now)
	if a.Commands.RetryRow != nil {
		t.Fatal("buildImportsApp wired the retry without the kinds' handlers")
	}
	if withInboxRetry(nil, time.Now, a, bridges.ImportHandlers{}).Commands.RetryRow == nil {
		t.Fatal("withInboxRetry left the retry unwired")
	}
}
