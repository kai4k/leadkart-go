package main

import (
	"testing"
	"time"

	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// Orders' customer_accounts import is wired only with the whole of importDeps (the ledger and the
// budget): without either the handler stays nil, so Orders does not register its route (no nil
// ledger's or nil budget's 500).
func TestCustomerAccountsImport_IsWiredOnlyWithTheLedgerAndTheBudget(t *testing.T) {
	t.Parallel()
	ledger := importLedger(buildImportsApp(nil, time.Now))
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
		got := withCustomerAccountsImport(ordersapp.Application{}, nil, tc.deps, nil)
		if wired := got.Commands.ImportCustomerAccounts != nil; wired != tc.wired {
			t.Errorf("%s: wired = %v, want %v", tc.name, wired, tc.wired)
		}
	}
}
