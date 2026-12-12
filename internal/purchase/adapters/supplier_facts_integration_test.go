//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// The workbook importer reads a batch's maker by supplier id (a landed manufacturer key) or by its
// exact name, case and outer spaces ignored, only within the company.
func TestSupplierFacts_ByIDAndByExactName(t *testing.T) {
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	reader := adapters.NewReader(pool, tx)
	ctx := t.Context()
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	operator := uuid.New()
	add := func(tid tenant.ID, name, licence string) *supplier.Supplier {
		t.Helper()
		s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: operator,
			Details: supplier.Details{Name: name, Kind: supplier.KindManufacturer, StateCode: "27", MfgLicence: licence}, Now: supplierImportedAt}, anOrigin())
		require.NoError(t, err)
		require.NoError(t, repo.Add(ctx, s))
		return s
	}
	medisun := add(tid, "Medisun Labs", "MH-MFG-0101")
	aster := add(tid, "Aster Pharma", "")
	foreign := add(other, "Foreign Maker", "MH-MFG-0909")

	byID, err := reader.SupplierFactsByIDs(ctx, tid, []string{medisun.ID().String(), foreign.ID().String()})
	require.NoError(t, err)
	require.Equal(t, []query.SupplierFact{{ID: medisun.ID().String(), Name: "Medisun Labs", MfgLicence: "MH-MFG-0101"}}, byID,
		"another company's supplier is not answered")

	byName, err := reader.SupplierFactsByNames(ctx, tid, []string{"  aster PHARMA ", "Foreign Maker", "Nobody"})
	require.NoError(t, err)
	require.Equal(t, map[string][]query.SupplierFact{"  aster PHARMA ": {{ID: aster.ID().String(), Name: "Aster Pharma"}}}, byName)
}

// An opening_bills import works a supplier's missing due date out from its payment terms: read by id,
// only within the company.
func TestSupplierTerms_ByID(t *testing.T) {
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	reader := adapters.NewReader(pool, tx)
	ctx := t.Context()
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	add := func(tid tenant.ID, terms int, msme supplier.MSMECategory) *supplier.Supplier {
		t.Helper()
		d := supplier.Details{Name: "Supplier " + ids.NewV7().String(), Kind: supplier.KindOther, StateCode: "27", PaymentTermsDays: terms}
		if msme != supplier.MSMENone {
			d.MSMECategory, d.MSMEUdyam = msme, "UDYAM-MH-00-0000001"
		}
		s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: uuid.New(),
			Details: d, Now: supplierImportedAt}, anOrigin())
		require.NoError(t, err)
		require.NoError(t, repo.Add(ctx, s))
		return s
	}
	plain, small, foreign := add(tid, 30, supplier.MSMENone), add(tid, 60, supplier.MSMESmall), add(other, 15, supplier.MSMENone)

	got, err := reader.SupplierTermsByIDs(ctx, tid, []string{plain.ID().String(), small.ID().String(), foreign.ID().String()})
	require.NoError(t, err)
	require.ElementsMatch(t, []query.SupplierPaymentTerms{
		{ID: plain.ID().String(), PaymentTermsDays: 30},
		{ID: small.ID().String(), PaymentTermsDays: 60, MSMECategory: supplier.MSMESmall},
	}, got, "another company's supplier is not answered")
}
