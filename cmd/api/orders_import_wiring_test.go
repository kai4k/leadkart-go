package main

import (
	"testing"
	"time"

	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// Orders' workbook imports (customer_accounts, opening_bills) are wired only with the whole of
// importDeps (the ledger and the budget): without either the handlers stay nil, so Orders does not
// register their routes (no nil ledger's or nil budget's 500).
func TestOrdersImports_AreWiredOnlyWithTheLedgerAndTheBudget(t *testing.T) {
	t.Parallel()
	ledger := importLedger(wireImports(newHostDeps(nil, nil, nil, time.Now)))
	for _, tc := range []struct {
		name  string
		deps  importDeps
		wired bool
	}{
		{"zero", importDeps{}, false},
		{"no budget", importDeps{Ledger: ledger}, false},
		{"no ledger", importDeps{Budget: openBudget{}}, false},
		{"both", importDeps{Ledger: ledger, Budget: openBudget{}}, true},
	} {
		got := withOrdersImports(ordersapp.Application{}, nil, tc.deps, nil)
		if wired := got.Commands.ImportCustomerAccounts != nil; wired != tc.wired {
			t.Errorf("%s: customer_accounts wired = %v, want %v", tc.name, wired, tc.wired)
		}
		if wired := got.Commands.ImportOpeningBills != nil; wired != tc.wired {
			t.Errorf("%s: opening_bills wired = %v, want %v", tc.name, wired, tc.wired)
		}
	}
}
