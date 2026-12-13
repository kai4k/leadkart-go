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
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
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

// payables records the filter a payables read was asked with.
type payables struct {
	query.BillReader
	got *query.PayablesFilter
}

func (p payables) Payables(_ context.Context, _ tenant.ID, f query.PayablesFilter, _ query.Page) (pagination.Page[query.PayableRow], error) {
	*p.got = f
	return pagination.Page[query.PayableRow]{}, nil
}

// Lane OA round 1: ?missing=bill_number opens the opening bills imported without a number (the rows the
// data-completeness count of opening_payable counts); any other gap names nothing the list holds.
func TestListPayables_MissingNamesOnlyTheBillNumber(t *testing.T) {
	t.Parallel()
	var got query.PayablesFilter
	h := query.NewListPayablesHandler(payables{got: &got})
	tid := tenant.ID(ids.NewV7().String())

	_, err := h.Handle(t.Context(), query.ListPayablesQuery{TenantID: tid, Filter: query.PayablesFilter{Missing: "bill_number"}})
	require.NoError(t, err)
	require.Equal(t, "bill_number", got.Missing)
	_, err = h.Handle(t.Context(), query.ListPayablesQuery{TenantID: tid, Filter: query.PayablesFilter{Missing: "drug_licence"}})
	require.ErrorIs(t, err, query.ErrInvalidMissingFilter)
}

// namer answers one supplier's name.
type namer struct{ id, name string }

func (n namer) SupplierNames(context.Context, tenant.ID, []string) (map[string]string, error) {
	return map[string]string{n.id: n.name}, nil
}

// Lane OA round 1: one opening payable is read as its own GET (the answer of the fill of its number), with
// its supplier's name; another company's or an unknown one is not found.
func TestGetOpeningPayable_ReadsTheEntryAndItsSupplier(t *testing.T) {
	t.Parallel()
	repo, tid, sup := openingpayabletest.NewFakeRepository(), tenant.ID(ids.NewV7().String()), ids.NewV7().String()
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Kind: openingpayable.KindBill,
		BillDate: queriesNow.AddDate(0, -2, 0), TermsDays: 30, OpenPaise: 50_000, ImportID: ids.NewV7().String(),
		Actor: membership.ID(ids.NewV7().String()), Now: queriesNow,
	})
	require.NoError(t, err)
	require.NoError(t, repo.AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}))
	h := query.NewGetOpeningPayableHandler(repo, namer{id: sup, name: "Carton Co"})

	v, err := h.Handle(t.Context(), query.GetOpeningPayableQuery{TenantID: tid, OpeningPayableID: o.ID()})
	require.NoError(t, err)
	require.Equal(t, o.ID(), v.OpeningPayable.ID())
	require.Equal(t, "Carton Co", v.SupplierName)
	_, err = h.Handle(t.Context(), query.GetOpeningPayableQuery{TenantID: tenant.ID(ids.NewV7().String()), OpeningPayableID: o.ID()})
	require.ErrorIs(t, err, openingpayable.ErrNotFound)
}
