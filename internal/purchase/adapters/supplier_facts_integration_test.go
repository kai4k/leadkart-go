//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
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
	t.Parallel()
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

// A supplier an import landed is read by its source key, only within the company: RLS keeps another
// company's supplier of the same key out of the answer.
func TestSupplierFactsReader_ByKeyUnderRLS(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	reader := adapters.NewReader(pool, tx)
	ctx := t.Context()
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	land := func(tid tenant.ID, key, name, licence string) *supplier.Supplier {
		t.Helper()
		s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: uuid.New(),
			Details: supplier.Details{Name: name, Kind: supplier.KindManufacturer, StateCode: "27", MfgLicence: licence}, Now: supplierImportedAt},
			bulkimport.Origin{ImportID: uuid.New(), SourceKey: key})
		require.NoError(t, err)
		require.NoError(t, repo.AddMany(ctx, tid, []*supplier.Supplier{s}))
		return s
	}
	medisun := land(tid, "SUP-1", "Medisun Labs", "MH-MFG-0101")
	land(other, "SUP-2", "Foreign Maker", "MH-MFG-0909")
	land(other, "SUP-1", "Same Key Elsewhere", "")

	got, err := reader.SupplierFactsByKeys(ctx, tid, []string{"SUP-1", "SUP-2", "NOPE"})
	require.NoError(t, err)
	require.Equal(t, map[string]query.SupplierFact{"SUP-1": {ID: medisun.ID().String(), Name: "Medisun Labs", MfgLicence: "MH-MFG-0101"}}, got)
}
