//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

var supplierImportedAt = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// An operator imports a manufacturer and a trader (kind supplier) without the drug licence their kinds
// need, and a packing supplier: all land, the author is the operator, and ?missing= finds the
// manufacturer and the trader by the licence they lack (controller ruling c2).
func TestListSuppliers_MissingFilter(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	reader := adapters.SupplierReader{Reader: adapters.NewReader(pool, tx)}
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	operator := uuid.New()

	add := func(s *supplier.Supplier, err error) *supplier.Supplier {
		t.Helper()
		require.NoError(t, err)
		require.NoError(t, repo.Add(ctx, s))
		return s
	}
	maker := add(supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: operator,
		Details: supplier.Details{Name: "Nemo Labs", Kind: supplier.KindManufacturer, StateCode: "27", MfgLicence: "MH-MFG-0001"}, Now: supplierImportedAt}, anOrigin()))
	add(supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: operator,
		Details: supplier.Details{Name: "Trade Link", Kind: supplier.KindSupplier, StateCode: "27"}, Now: supplierImportedAt}, anOrigin()))
	add(supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: operator,
		Details: supplier.Details{Name: "Box Co", Kind: supplier.KindPacking, StateCode: "27"}, Now: supplierImportedAt}, anOrigin()))
	add(supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Actor: membership.ID(uuid.NewString()),
		Details: supplier.Details{Name: "Full Maker", Kind: supplier.KindManufacturer, StateCode: "27", DrugLicence: "MH-DL-20B-0001", MfgLicence: "MH-MFG-0002"}, Now: supplierImportedAt}))

	got, err := repo.GetByID(ctx, tid, maker.ID())
	require.NoError(t, err)
	require.Equal(t, operator, got.OperatorPersonID())
	require.Empty(t, got.CreatedBy(), "an operator wrote it, not a member")
	require.Equal(t, []string{supplier.FieldDrugLicence}, completeness.Fields(got.MissingFields()))

	list := func(missing string) map[string][]string {
		t.Helper()
		page, err := reader.ListPage(ctx, tid, query.SupplierFilter{Missing: missing}, query.Page{PageSize: 50})
		require.NoError(t, err)
		out := map[string][]string{}
		for _, r := range page.Items {
			out[r.Name] = r.MissingFields
		}
		return out
	}
	require.Equal(t, map[string][]string{"Nemo Labs": {supplier.FieldDrugLicence}, "Trade Link": {supplier.FieldDrugLicence}},
		list(supplier.FieldDrugLicence), "a trader needs its drug licence too")
	require.Empty(t, list(supplier.FieldMfgLicence))
	all := list("")
	require.Len(t, all, 4)
	require.Empty(t, all["Full Maker"])
	require.Empty(t, all["Box Co"], "a packing supplier needs no licence")
}
