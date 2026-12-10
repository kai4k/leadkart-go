package bulkimport_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// One route table: the client (cmd/import-workbook) and the body-limit answer read the same paths.
func TestPathOf_EveryBuiltKindHasOneRoute(t *testing.T) {
	t.Parallel()
	for kind, want := range map[bulkimport.Kind]string{
		bulkimport.KindUsers:            "/api/v1/users/bulk",
		bulkimport.KindSuppliers:        "/api/v1/purchase/suppliers/bulk",
		bulkimport.KindProducts:         "/api/v1/inventory/products/bulk",
		bulkimport.KindBatches:          "/api/v1/inventory/batches/bulk",
		bulkimport.KindCustomerAccounts: "/api/v1/orders/customer-accounts/bulk",
		bulkimport.KindOpeningBills:     "/api/v1/orders/opening-bills/bulk",
	} {
		got, ok := bulkimport.PathOf(kind)
		require.True(t, ok, kind)
		require.Equal(t, want, got)
		require.Contains(t, bulkimport.Paths(), got)
	}
	_, ok := bulkimport.PathOf(bulkimport.KindLeads)
	require.False(t, ok, "leads has no bulk route yet")
	require.Len(t, bulkimport.Paths(), 6)
}
