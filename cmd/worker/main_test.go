package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/leadkart/leadkart-go/cmd/internal/listregistry"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// Review G2c N7: the dead-letter replay job is registered with the worker (a river
// worker for its kind) AND scheduled (a periodic job). Either one missing and every
// timed-out dead letter waits for a person. The composition root is read, as
// cmd/api/argon_gate_wiring_test.go reads its own.
func TestWiring_TheDeadLetterReplayJobIsRegisteredAndScheduled(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "jobs" {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewDeadLetterReplayWorker", "DeadLetterReplayPeriodicJob"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls jobs.%s %d times, want once", want, calls[want])
		}
	}
}

// Workbook importer Task 7 (review): the worker hosts the imports module's handlers of Inventory's
// catalogue chunks (inventory.products_imported.v1, inventory.batches_imported.v1), built once and
// registered once: without them no products or batches chunk reaches the import log.
func TestWiring_TheCatalogueChunkHandlersAreRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_imports.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "importssubscribers" {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewInventoryChunksSubscriber", "InventoryHandlers"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls importssubscribers.%s %d times, want once", want, calls[want])
		}
	}
}

// Review RL M-2: the worker hosts Inventory's maker relink (the subscriber on purchase.suppliers_imported.v1
// and on Inventory's own import chunks), built once and registered once: without it a product or batch
// that named a held supplier is never linked when it lands.
func TestWiring_TheMakerRelinkIsRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_inventory.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "inventorysubscribers" {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewMakerRelinkSubscriber", "MakerRelinkHandlers"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls inventorysubscribers.%s %d times, want once", want, calls[want])
		}
	}
}

// Lane OW: the worker hosts CRM's owner relink (the subscriber on Identity's member events and on CRM's own
// import chunks), built once and registered once: without it a customer whose owner joined after the
// import waits unowned for ever.
func TestWiring_TheOwnerRelinkIsRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_crm.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "crmsubscribers" || pkg.Name == "crmcommand") {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewOwnerRelinkSubscriber", "OwnerRelinkHandlers", "NewClaimOwnersHandler"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls %s %d times, want once", want, calls[want])
		}
	}
}

// Round 4 (ADR 00NN §4): the worker seals every registered list spec in run, failing on a refusal, before
// it wires a module or runs a service, so an export or report job parses only through a list's sealed
// instance. The composition root needs a database to wire, so it is read; the call it makes leaves every
// spec every module's ListSpecs answers, and every web-only one, sealed.
func TestWiring_EveryListSpecIsSealedBeforeTheWorkerRuns(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string][]token.Pos{} // callee -> where run calls it
	var sealChecked bool
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "run" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if ifs, ok := n.(*ast.IfStmt); ok && returnsOnSealError(ifs) {
				sealChecked = true
			}
			if call, ok := n.(*ast.CallExpr); ok {
				name := calleeName(call)
				pos[name] = append(pos[name], call.Pos())
			}
			return true
		})
	}
	seals := pos["listregistry.Seal"]
	if len(seals) != 1 || !sealChecked {
		t.Fatalf("run calls listregistry.Seal %d times (want once, as `if err := listregistry.Seal(); err != nil { return ... }`)", len(seals))
	}
	for _, later := range []string{"wireModules", "runWorkerServices"} {
		if len(pos[later]) == 0 || pos[later][0] < seals[0] {
			t.Errorf("run calls %s before listregistry.Seal (or not at all): the lists must be sealed first", later)
		}
	}
	if err := listregistry.Seal(); err != nil {
		t.Fatalf("listregistry.Seal: %v", err)
	}
	specs := listregistry.All()
	if len(specs) == 0 {
		t.Fatal("the registry lists nothing: nothing to prove sealed")
	}
	for _, s := range specs {
		if err := listquery.Sealed(s); err != nil {
			t.Errorf("after listregistry.Seal: %v", err)
		}
	}
}

// calleeName is a call's callee as written: "f" or "pkg.F" ("" for anything else).
func calleeName(e ast.Expr) string {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return ""
	}
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		if x, ok := fn.X.(*ast.Ident); ok {
			return x.Name + "." + fn.Sel.Name
		}
	}
	return ""
}

// returnsOnSealError reports `if err := listregistry.Seal(); err != nil { return ... }`.
func returnsOnSealError(ifs *ast.IfStmt) bool {
	as, ok := ifs.Init.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 || calleeName(as.Rhs[0]) != "listregistry.Seal" || len(ifs.Body.List) == 0 {
		return false
	}
	_, returns := ifs.Body.List[0].(*ast.ReturnStmt)
	return returns
}
