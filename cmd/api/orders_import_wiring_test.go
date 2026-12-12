package main

import (
	"testing"
	"time"

	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// Orders' workbook imports (customer_accounts, opening_bills) are wired only with the whole of
// importDeps (the ledger): without it the handlers stay nil, so Orders does not register their
// routes (no nil ledger's 500).
func TestOrdersImports_AreWiredOnlyWithTheLedger(t *testing.T) {
	t.Parallel()
	ledger := importLedger(wireImports(newHostDeps(nil, nil, nil, time.Now)))
	for _, tc := range []struct {
		name  string
		deps  importDeps
		wired bool
	}{
		{"zero", importDeps{}, false},
		{"the ledger", importDeps{Ledger: ledger}, true},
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
