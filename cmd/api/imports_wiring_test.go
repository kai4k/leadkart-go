package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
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
	ledger := importLedger(wireImports(newHostDeps(nil, nil, nil, time.Now)))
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
	app := wirePurchase(newHostDeps(nil, nil, nil, time.Now), importDeps{Ledger: ledger, Budget: allowEveryChunk{}})
	_, err := app.Commands.ImportSuppliers.Handle(t.Context(), purchasecommand.ImportSuppliersCommand{
		TenantID: tenant.ID(uuid.NewString()),
		Actor:    bulkimport.Actor{MembershipID: uuid.New()},
		Request: bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{DryRun: true, ImportID: uuid.New(),
			Rows: []purchasecommand.ImportSupplierRow{{Key: "S1", Name: "Medisun Labs"}}}})
	if !errors.Is(err, errLedgerRead) || ledger.reads != 1 {
		t.Fatalf("Handle = %v after %d ledger reads; want the importDeps ledger read once", err, ledger.reads)
	}
}

// An importDeps without both its ledger and its budget (a fixture that imports nothing) leaves every
// per-row kind unwired, so its module serves no import route: building the modules needs neither (the
// kinds' constructors would refuse a nil one).
func TestImportDeps_WithoutLedgerAndBudgetTheKindsStayUnwired(t *testing.T) {
	t.Parallel()
	for name, deps := range map[string]importDeps{
		"zero":      {},
		"no budget": {Ledger: &refusingLedger{}},
		"no ledger": {Budget: allowEveryChunk{}},
	} {
		purchase := wirePurchase(newHostDeps(nil, nil, nil, time.Now), deps)
		if purchase.Now == nil || purchase.Commands.ImportSuppliers != nil {
			t.Errorf("%s: Purchase built %v, supplier import wired %v; want built, unwired", name, purchase.Now != nil, purchase.Commands.ImportSuppliers != nil)
		}
		inventory := wireInventory(newHostDeps(nil, nil, nil, nil), deps)
		if inventory.Commands.ImportProducts != nil || inventory.Commands.ImportBatches != nil {
			t.Errorf("%s: the catalogue imports are wired; want unwired", name)
		}
		orders := wireOrders(newHostDeps(nil, nil, nil, time.Now), deps)
		if orders.Commands.ImportCustomerAccounts != nil || orders.Commands.ImportOpeningBills != nil {
			t.Errorf("%s: the Orders imports are wired; want unwired", name)
		}
	}
}

// With its ledger and budget every per-row kind is wired.
func TestImportDeps_WiresEveryKind(t *testing.T) {
	t.Parallel()
	apps := wireImporting(newHostDeps(nil, nil, nil, time.Now), allowEveryChunk{})
	h := apps.handlers()
	if h.Suppliers == nil || h.Products == nil || h.Batches == nil || h.CustomerAccounts == nil || h.OpeningBills == nil {
		t.Fatalf("handlers = %+v; want every kind wired", h)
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
// Purchase, Inventory and Orders): wireImports leaves it out, so a fixture serving the imports
// module without the kinds never mounts the retry route.
func TestImportsApp_TheRetryIsWiredWithTheKindsHandlers(t *testing.T) {
	t.Parallel()
	a := wireImports(newHostDeps(nil, nil, nil, time.Now))
	if a.Commands.RetryRow != nil {
		t.Fatal("wireImports wired the retry without the kinds' handlers")
	}
	if withInboxRetry(nil, time.Now, a, bridges.ImportHandlers{}).Commands.RetryRow == nil {
		t.Fatal("withInboxRetry left the retry unwired")
	}
}

// The API builds the imports module and the modules whose workbook kinds land through it in one place
// (wireImporting), and that place serves the Import inbox's retry over every kind's handler: a
// composition that drops withInboxRetry fails here (Task 11 review M6).
func TestImportingApps_ServeTheInboxRetry(t *testing.T) {
	t.Parallel()
	apps := wireImporting(newHostDeps(nil, nil, nil, time.Now), allowEveryChunk{})
	if apps.Imports.Commands.RetryRow == nil {
		t.Fatal("wireImporting left the Import inbox retry unwired")
	}
}

// wireImporting is the only caller of the builders it composes in the API's non-test code, and
// run calls it: main cannot build the imports module (or a per-row kind) around it, so the retry the
// test above pins is the one main serves.
func TestImportingApps_AreTheOnlyCompositionMainUses(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	composed := map[string]bool{"wireImports": true, "wirePurchase": true, "wireInventory": true,
		"wireOrders": true, "withInboxRetry": true}
	runCallsIt := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				if composed[id.Name] && fn.Name.Name != "wireImporting" {
					t.Errorf("%s calls %s outside wireImporting", fn.Name.Name, id.Name)
				}
				if id.Name == "wireImporting" && fn.Name.Name == "run" {
					runCallsIt = true
				}
				return true
			})
		}
	}
	if !runCallsIt {
		t.Error("run does not build the importing modules through wireImporting")
	}
}
