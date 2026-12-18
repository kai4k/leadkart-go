package adapters_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// AC3b fix wave 2 (F6): a rep's scope is walked customer by customer up to adapters.ScopeWalkMaxCustomers, and past it the
// company's walk of the sort's index carries the scope as a residual: the switch is at the threshold, not a customer before or after.
func TestWalksPerCustomer_SwitchesAtTheScopeThreshold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		customers int
		want      bool
	}{
		{1, true},
		{adapters.ScopeWalkMaxCustomers - 1, true},
		{adapters.ScopeWalkMaxCustomers, true},
		{adapters.ScopeWalkMaxCustomers + 1, false},
		{2_000, false},
	} {
		if got := adapters.WalksPerCustomer(tc.customers); got != tc.want {
			t.Errorf("a scope of %d customers walks per customer: %v, want %v", tc.customers, got, tc.want)
		}
	}
}
