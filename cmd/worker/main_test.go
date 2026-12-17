package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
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

// Apply credit plan 2 T2: the worker hosts the cheque token (the order takes a cleared cheque line as its token, and
// gives it back when the line is returned), built once and registered once: without it a cheque never pays a token.
func TestWiring_TheChequeTokenIsRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_orders.go", nil, 0)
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
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "orderssubscribers" || pkg.Name == "orderscommand") {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewChequeTokenSubscriber", "ChequeTokenHandlers", "NewTakeChequeTokenHandler", "NewReturnChequeTokenHandler"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls %s %d times, want once", want, calls[want])
		}
	}
}

// Apply credit plan 2 T3: the worker hosts the invoice's money step (an issued invoice opens its receivable by
// orders.invoice_issued.v1, under the customer's money lock), built once and registered once: without it an invoice
// is never owed.
func TestWiring_TheInvoiceReceivableIsRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_orders.go", nil, 0)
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
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "orderssubscribers" || pkg.Name == "orderscommand") {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewInvoiceReceivableSubscriber", "InvoiceReceivableHandlers", "NewOpenInvoiceReceivableHandler"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls %s %d times, want once", want, calls[want])
		}
	}
}

func TestWiring_TheDueReminderNoticesAreRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_notifications.go", nil, 0)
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
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "notificationssubscribers" {
				calls[sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{"NewReminderDueSubscriber", "NewLeadConvertedSubscriber", "CrmFollowUpHandlers"} {
		if calls[want] != 1 {
			t.Errorf("cmd/worker calls %s %d times, want once", want, calls[want])
		}
	}
}

// Plan W3 lists 3 review I7: the due-reminder scan (its river worker and its periodic job) and the lead projection's
// handlers are wired once. Without the scan no reminder_due notice is ever raised; without the handlers the lead list's
// last_contacted and next_follow_up columns stay empty. The composition root is read: each name used once.
func TestWiring_TheDueScanAndTheLeadProjectionAreRegistered(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "wire_crm.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	uses := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "crmjobs" || pkg.Name == "crmsubscribers") {
				uses[pkg.Name+"."+sel.Sel.Name]++
			}
		}
		return true
	})
	for _, want := range []string{
		"crmjobs.NewReminderDueScanWorker", "crmjobs.ReminderDueScanJob", "crmjobs.ReminderDueScanInterval",
		"crmsubscribers.NewLeadProjectionSubscriber", "crmsubscribers.LeadProjectionHandlers",
		"crmsubscribers.NewLeadLostSubscriber", "crmsubscribers.LeadLostHandlers",
	} {
		if uses[want] != 1 {
			t.Errorf("cmd/worker wire_crm.go uses %s %d times, want once", want, uses[want])
		}
	}
}
