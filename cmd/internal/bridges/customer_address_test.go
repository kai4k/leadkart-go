package bridges

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// countingAddressReader counts the reads that reached CRM.
type countingAddressReader struct{ reads *int }

func (r countingAddressReader) LeadAddressFacts(context.Context, tenant.ID, crmlead.ID) (crmquery.LeadAddressFacts, error) {
	*r.reads++
	return crmquery.LeadAddressFacts{Name: "City Medicos", HasAddress: true, HasPincode: true}, nil
}

// The address step is one part of the dispatch transaction (ADR 0072): called without one it fails
// closed and CRM is never read on a connection of its own.
func TestCustomerAddressBridge_RefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	reads := 0
	b := CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(countingAddressReader{reads: &reads})}

	_, err := b.AddressFacts(t.Context(), tenant.ID("0190a000-0000-7000-8000-000000000001"), "0190a000-0000-7000-8000-000000000002")

	if !errors.Is(err, pg.ErrNoActiveTx) {
		t.Fatalf("err = %v, want pg.ErrNoActiveTx", err)
	}
	if reads != 0 {
		t.Fatalf("CRM was read %d times outside the transaction", reads)
	}
}
