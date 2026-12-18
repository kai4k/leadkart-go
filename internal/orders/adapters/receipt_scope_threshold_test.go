package adapters_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// AC3b fix wave 3 (N2): a rep's scope is reduced to its customers who have receipts before a strategy is chosen (the scope is every lead
// assigned, most of them never paid). The company's walk of the sort's index, the scope a residual, answers only a dense scope: at least
// ScopeWalkMaxCustomers customers AND at least ScopeCompanyWalkPercent percent of the company's customers. Every other scope is read
// per customer, in chunks of ScopeWalkMaxCustomers merged.
func TestCompanyWalks_OnlyADenseScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		customers, others int // the scope's customers with receipts, the company's customer accounts
		want              bool
	}{
		{"a few customers", 1, 10, false},
		{"just under the floor of 200, whatever the share", adapters.ScopeWalkMaxCustomers - 1, adapters.ScopeWalkMaxCustomers - 1, false},
		{"the floor, all the company's customers", adapters.ScopeWalkMaxCustomers, adapters.ScopeWalkMaxCustomers, true},
		{"the floor at exactly 10%", adapters.ScopeWalkMaxCustomers, 10 * adapters.ScopeWalkMaxCustomers, true},
		{"the floor a customer under 10%", adapters.ScopeWalkMaxCustomers, 10*adapters.ScopeWalkMaxCustomers + 1, false},
		{"20 customers of a company of 100,000 receipts' customers", 20, 5_000, false},
		{"2,000 customers of 100,000", 2_000, 100_000, false},
		{"2,000 customers of 10,000", 2_000, 10_000, true},
		{"no accounts counted (an empty company)", 300, 0, true},
	} {
		if got := adapters.CompanyWalks(tc.customers, tc.others); got != tc.want {
			t.Errorf("%s: a scope of %d customers in a company of %d: company walk %v, want %v", tc.name, tc.customers, tc.others, got, tc.want)
		}
	}
}
