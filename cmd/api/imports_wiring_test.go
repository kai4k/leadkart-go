package main

import (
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

// An importDeps without its ledger (a fixture that imports nothing) leaves every
// per-row kind unwired, so its module serves no import route: building the modules needs none (the
// kinds' constructors would refuse a nil one).
func TestImportDeps_WithoutALedgerTheKindsStayUnwired(t *testing.T) {
	t.Parallel()
	for name, deps := range map[string]importDeps{
		"zero": {},
	} {
		purchase := wirePurchase(newHostDeps(nil, nil, nil, time.Now), deps)
		if purchase.Now == nil || purchase.Commands.ImportSuppliers != nil {
			t.Errorf("%s: Purchase built %v, supplier import wired %v; want built, unwired", name, purchase.Now != nil, purchase.Commands.ImportSuppliers != nil)
		}
		inventory := wireInventory(newHostDeps(nil, nil, nil, time.Now), deps)
		if inventory.Commands.ImportProducts != nil || inventory.Commands.ImportBatches != nil {
			t.Errorf("%s: the catalogue imports are wired; want unwired", name)
		}
	}
}

// With its ledger and budget every per-row kind is wired.
func TestImportDeps_WiresEveryKind(t *testing.T) {
	t.Parallel()
	apps := wireImporting(newHostDeps(nil, nil, nil, time.Now))
	orders := wireOrders(newHostDeps(nil, nil, nil, time.Now), importDeps{})
	if orders.Commands.ImportCustomerAccounts == nil || orders.Commands.ImportOpeningReceivables == nil {
		t.Fatalf("Orders imports = %v, %v; want both wired (they need no ledger: each record carries its own key)",
			orders.Commands.ImportCustomerAccounts != nil, orders.Commands.ImportOpeningReceivables != nil)
	}
	if apps.Inventory.Commands.ImportProducts == nil || apps.Inventory.Commands.ImportBatches == nil || apps.Purchase.Commands.ImportSuppliers == nil {
		t.Fatalf("catalogue imports wired = %v, %v, supplier import wired = %v; want every kind wired",
			apps.Inventory.Commands.ImportProducts != nil, apps.Inventory.Commands.ImportBatches != nil, apps.Purchase.Commands.ImportSuppliers != nil)
	}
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
	apps := wireImporting(newHostDeps(nil, nil, nil, time.Now))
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
