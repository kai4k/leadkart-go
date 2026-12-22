//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Dispatch's address step reads the customer's name and whether it has an address and a pincode
// (workbook importer Task 4): an imported customer may have neither, and another company's lead is
// not found.
func TestLeadDirectory_LeadAddressFacts(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	dir := adapters.NewLeadDirectory(pool, tx)
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	importID, operator := ids.NewV7().String(), uuid.New()

	whole := importedCustomer(t, tid, crmlead.Profile{ContactName: "Sharma Medicals", AddressLine1: "Shop 4", Pincode: "411001"}, importID, "", operator)
	noPin := importedCustomer(t, tid, crmlead.Profile{ContactName: "Gupta Pharma", AddressLine1: "MG Road"}, importID, "", operator)
	bare := importedCustomer(t, tid, crmlead.Profile{ContactName: "City Medicos"}, importID, "", operator)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{whole, noPin, bare}))

	for _, c := range []struct {
		lead *crmlead.CrmLead
		want query.LeadAddressFacts
	}{
		{whole, query.LeadAddressFacts{Name: "Sharma Medicals", HasAddress: true, HasPincode: true}},
		{noPin, query.LeadAddressFacts{Name: "Gupta Pharma", HasAddress: true}},
		{bare, query.LeadAddressFacts{Name: "City Medicos"}},
	} {
		got, err := dir.LeadAddressFacts(ctx, tid, c.lead.ID())
		require.NoError(t, err)
		require.Equal(t, c.want, got)
	}

	_, err := dir.LeadAddressFacts(ctx, other, whole.ID())
	require.ErrorIs(t, err, query.ErrLeadNotFound, "another company's lead is not read")
}
