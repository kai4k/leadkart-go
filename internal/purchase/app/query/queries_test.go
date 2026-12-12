package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material/materialtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
)

var queriesNow = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// balances answers a fixed balance; it stands for the supplier read port of the balance read.
type balances struct {
	query.SupplierReader
	outstanding, onAccount int64
}

func (b balances) Balance(context.Context, tenant.ID, string) (outstanding, onAccount int64, err error) {
	return b.outstanding, b.onAccount, nil
}

func aSupplier(t *testing.T, repo *suppliertest.FakeRepository, tid tenant.ID) *supplier.Supplier {
	t.Helper()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Actor: membership.ID(ids.NewV7().String()),
		Details: supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "27"}, Now: queriesNow})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), s))
	return s
}

// A supplier is read through the supplier read model; the balance is read only when asked for.
func TestGetSupplier_ReadsThroughTheReadModel(t *testing.T) {
	t.Parallel()
	repo, tid := suppliertest.NewFakeRepository(), tenant.ID(ids.NewV7().String())
	s := aSupplier(t, repo, tid)
	h := query.NewGetSupplierHandler(repo, balances{outstanding: 120_000, onAccount: 5_000})

	plain, err := h.Handle(t.Context(), query.GetSupplierQuery{TenantID: tid, SupplierID: s.ID()})
	require.NoError(t, err)
	require.Equal(t, s.ID(), plain.Supplier.ID())
	require.False(t, plain.BalanceShown)

	money, err := h.Handle(t.Context(), query.GetSupplierQuery{TenantID: tid, SupplierID: s.ID(), WithBalance: true})
	require.NoError(t, err)
	require.True(t, money.BalanceShown)
	require.Equal(t, int64(120_000), money.OutstandingPaise)
	require.Equal(t, int64(5_000), money.OnAccountPaise)

	_, err = h.Handle(t.Context(), query.GetSupplierQuery{TenantID: tenant.ID(ids.NewV7().String()), SupplierID: s.ID()})
	require.ErrorIs(t, err, supplier.ErrNotFound, "another company's supplier is not found")
}

// The lists refuse a filter outside its closed set before they read anything.
func TestListSuppliers_RefusesAFilterOutsideItsSet(t *testing.T) {
	t.Parallel()
	h := query.NewListSuppliersHandler(nil) // never reached: the filter is judged first
	for _, f := range []query.SupplierFilter{{Active: "maybe"}, {Kind: "wizard"}} {
		_, err := h.Handle(t.Context(), query.ListSuppliersQuery{TenantID: "t", Filter: f})
		require.ErrorIs(t, err, query.ErrInvalidFilter)
	}
	_, err := h.Handle(t.Context(), query.ListSuppliersQuery{TenantID: "t", Filter: query.SupplierFilter{Missing: "colour"}})
	require.ErrorIs(t, err, query.ErrInvalidMissingFilter)
}

func TestListMaterials_RefusesAnActiveFilterOutsideItsSet(t *testing.T) {
	t.Parallel()
	_, err := query.NewListMaterialsHandler(nil).Handle(t.Context(), query.ListMaterialsQuery{TenantID: "t", Active: "maybe"})
	require.ErrorIs(t, err, query.ErrInvalidFilter)
}

// movements answers a fixed page of a material's ledger.
type movements struct {
	query.MaterialReader
	page pagination.Page[query.MovementRow]
}

func (m movements) Movements(context.Context, tenant.ID, string, query.Page) (pagination.Page[query.MovementRow], error) {
	return m.page, nil
}

// A material is read through the material read model, and its ledger only for a material of the company.
func TestGetMaterial_ReadsThroughTheReadModel(t *testing.T) {
	t.Parallel()
	repo, tid := materialtest.NewFakeRepository(), tenant.ID(ids.NewV7().String())
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: membership.ID(ids.NewV7().String()),
		Details: material.Details{Name: "Alu foil", Unit: "kg"}, Now: queriesNow})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), m))

	got, err := query.NewGetMaterialHandler(repo).Handle(t.Context(), query.GetMaterialQuery{TenantID: tid, MaterialID: m.ID()})
	require.NoError(t, err)
	require.Equal(t, m.ID(), got.Material.ID())
	_, err = query.NewGetMaterialHandler(repo).Handle(t.Context(), query.GetMaterialQuery{TenantID: tid, MaterialID: material.ID(ids.NewV7().String())})
	require.ErrorIs(t, err, material.ErrNotFound)

	want := pagination.Page[query.MovementRow]{Items: []query.MovementRow{{}}}
	ledger := query.NewListMaterialMovementsHandler(repo, movements{page: want})
	page, err := ledger.Handle(t.Context(), query.ListMaterialMovementsQuery{TenantID: tid, MaterialID: m.ID()})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	_, err = ledger.Handle(t.Context(), query.ListMaterialMovementsQuery{TenantID: tenant.ID(ids.NewV7().String()), MaterialID: m.ID()})
	require.ErrorIs(t, err, material.ErrNotFound, "another company's material has no ledger here")
}
