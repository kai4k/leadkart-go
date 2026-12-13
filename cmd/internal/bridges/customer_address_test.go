package bridges

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// countingAddressReader counts the reads that reached CRM.
type countingAddressReader struct{ reads *int }

func (r countingAddressReader) LeadAddressFacts(context.Context, tenant.ID, crmlead.ID) (crmquery.LeadAddressFacts, error) {
	*r.reads++
	return crmquery.LeadAddressFacts{Name: "City Medicos", HasAddress: true, HasPincode: false}, nil
}

// The address bridge is a plain query bridge (the dispatch is a saga, design X4E §2): it reads CRM on whatever
// context it is given, with no transaction, and relays CRM's facts.
func TestCustomerAddressBridge_ReadsWithoutATransaction(t *testing.T) {
	t.Parallel()
	reads := 0
	b := CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(countingAddressReader{reads: &reads})}

	got, err := b.AddressFacts(t.Context(), tenant.ID("0190a000-0000-7000-8000-000000000001"), "0190a000-0000-7000-8000-000000000002")

	require.NoError(t, err)
	require.Equal(t, 1, reads)
	require.Equal(t, "City Medicos", got.Name)
	require.True(t, got.HasAddress)
	require.False(t, got.HasPincode)
}
