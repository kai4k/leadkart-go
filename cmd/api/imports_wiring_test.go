package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every per-row kind is wired: CRM's, Orders', Inventory's and Purchase's import handlers (each record carries
// its own key; no ledger is shared).
func TestImportingApps_WireEveryKind(t *testing.T) {
	t.Parallel()
	deps := lazyHostDeps(t)
	apps := wireImporting(deps)
	if wireCrm(deps).Commands.ImportCustomers == nil {
		t.Fatal("CRM's customers import is not wired")
	}
	if apps.Orders.Commands.ImportCustomerAccounts == nil || apps.Orders.Commands.ImportOpeningReceivables == nil {
		t.Fatalf("Orders imports = %v, %v; want both wired",
			apps.Orders.Commands.ImportCustomerAccounts != nil, apps.Orders.Commands.ImportOpeningReceivables != nil)
	}
	if apps.Inventory.Commands.ImportProducts == nil || apps.Inventory.Commands.ImportBatches == nil {
		t.Fatal("the catalogue imports are not wired")
	}
	if apps.Purchase.Commands.ImportSuppliers == nil || apps.Purchase.Commands.ImportOpeningPayables == nil {
		t.Fatal("Purchase's imports are not wired")
	}
}

type allowEveryChunk struct{}

func (allowEveryChunk) Allow(string) (bool, time.Duration) { return true, 0 }

// wireImporting is the only caller of the builders it composes in the API's non-test code, and
// run calls it: main cannot build the imports module (or a per-row kind) around it.
func TestImportingApps_AreTheOnlyCompositionMainUses(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	composed := map[string]bool{"wireImports": true, "wirePurchase": true, "wireInventory": true,
		"wireOrders": true}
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
