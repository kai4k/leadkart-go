package query_test

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material/materialtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

var queriesNow = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// balances answers a fixed balance; it stands for the supplier read port of the balance read.
type balances struct {
	query.SupplierReader
	outstanding, onAccount int64
}

func (b balances) Balance(context.Context, tenancy.ID, string) (outstanding, onAccount int64, err error) {
	return b.outstanding, b.onAccount, nil
}

func aSupplier(t *testing.T, repo *suppliertest.FakeRepository, tid tenancy.ID) *supplier.Supplier {
	t.Helper()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
		Details: supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "27"}, Now: queriesNow})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), s))
	return s
}

// A supplier is read through the supplier read model; the balance is read only when asked for.
func TestGetSupplier_ReadsThroughTheReadModel(t *testing.T) {
	t.Parallel()
	repo, tid := suppliertest.NewFakeRepository(), tenancy.ID(ids.NewV7().String())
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

	_, err = h.Handle(t.Context(), query.GetSupplierQuery{TenantID: tenancy.ID(ids.NewV7().String()), SupplierID: s.ID()})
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

func (m movements) Movements(context.Context, tenancy.ID, string, query.Page) (pagination.Page[query.MovementRow], error) {
	return m.page, nil
}

// A material's ledger is read only for a material of the company.
func TestListMaterialMovements_OnlyForAMaterialOfTheCompany(t *testing.T) {
	t.Parallel()
	repo, tid := materialtest.NewFakeRepository(), tenancy.ID(ids.NewV7().String())
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
		Details: material.Details{Name: "Alu foil", Unit: "kg"}, Now: queriesNow})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), m))

	want := pagination.Page[query.MovementRow]{Items: []query.MovementRow{{}}}
	ledger := query.NewListMaterialMovementsHandler(repo, movements{page: want})
	page, err := ledger.Handle(t.Context(), query.ListMaterialMovementsQuery{TenantID: tid, MaterialID: m.ID()})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	_, err = ledger.Handle(t.Context(), query.ListMaterialMovementsQuery{TenantID: tenancy.ID(ids.NewV7().String()), MaterialID: m.ID()})
	require.ErrorIs(t, err, material.ErrNotFound, "another company's material has no ledger here")
}

// payables records the filter a payables read was asked with.
type payables struct {
	query.BillReader
	got *query.PayablesFilter
}

func (p payables) Payables(_ context.Context, _ tenancy.ID, f query.PayablesFilter, _ query.Page) (pagination.Page[query.PayableRow], error) {
	*p.got = f
	return pagination.Page[query.PayableRow]{}, nil
}

// Lane OA round 1: ?missing=bill_number opens the opening bills imported without a number (the rows the
// data-completeness count of opening_payable counts); any other gap names nothing the list holds.
func TestListPayables_MissingNamesOnlyTheBillNumber(t *testing.T) {
	t.Parallel()
	var got query.PayablesFilter
	h := query.NewListPayablesHandler(payables{got: &got})
	tid := tenancy.ID(ids.NewV7().String())

	_, err := h.Handle(t.Context(), query.ListPayablesQuery{TenantID: tid, Filter: query.PayablesFilter{Missing: "bill_number"}})
	require.NoError(t, err)
	require.Equal(t, "bill_number", got.Missing)
	_, err = h.Handle(t.Context(), query.ListPayablesQuery{TenantID: tid, Filter: query.PayablesFilter{Missing: "drug_licence"}})
	require.ErrorIs(t, err, query.ErrInvalidMissingFilter)
}

// namer answers one supplier's name.
type namer struct{ id, name string }

func (n namer) SupplierNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{n.id: n.name}, nil
}

// Lane OA round 1: one opening payable is read as its own GET (the answer of the fill of its number), with
// its supplier's name; another company's or an unknown one is not found.
func TestGetOpeningPayable_ReadsTheEntryAndItsSupplier(t *testing.T) {
	t.Parallel()
	repo, tid, sup := openingpayabletest.NewFakeRepository(), tenancy.ID(ids.NewV7().String()), ids.NewV7().String()
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Kind: openingpayable.KindBill,
		BillDate: queriesNow.AddDate(0, -2, 0), TermsDays: 30, OpenPaise: 50_000, ImportID: ids.NewV7().String(),
		Actor: memberid.ID(ids.NewV7().String()), Now: queriesNow,
	})
	require.NoError(t, err)
	require.NoError(t, repo.AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}))
	h := query.NewGetOpeningPayableHandler(repo, namer{id: sup, name: "Carton Co"})

	v, err := h.Handle(t.Context(), query.GetOpeningPayableQuery{TenantID: tid, OpeningPayableID: o.ID()})
	require.NoError(t, err)
	require.Equal(t, o.ID(), v.OpeningPayable.ID())
	require.Equal(t, "Carton Co", v.SupplierName)
	_, err = h.Handle(t.Context(), query.GetOpeningPayableQuery{TenantID: tenancy.ID(ids.NewV7().String()), OpeningPayableID: o.ID()})
	require.ErrorIs(t, err, openingpayable.ErrNotFound)
}

type itc04Reader struct {
	query.JobWorkReader
	out   query.Itc04
	reads int
}

func (r *itc04Reader) Itc04(context.Context, tenancy.ID, time.Time, time.Time, int) (query.Itc04, error) {
	r.reads++
	return r.out, nil
}

type companyFacts struct{ gst company.GST }

func (c companyFacts) CompanyGST(context.Context, tenancy.ID) (company.GST, error) { return c.gst, nil }

func itc04Query() query.Itc04Query {
	return query.Itc04Query{TenantID: tenancy.ID("t-1"), From: queriesNow.AddDate(0, -1, 0), To: queriesNow}
}

// A company without a GSTIN has no state: the return is refused as the missing_field problem of
// purchasing (preflight M5) before any row is read.
func TestItc04_CompanyWithoutGSTINIsRefused(t *testing.T) {
	t.Parallel()
	r := &itc04Reader{}
	h := query.NewItc04Handler(r, companyFacts{gst: company.GST{ID: "t-1", Name: "Medisun"}})

	_, err := h.Handle(t.Context(), itc04Query())

	var miss *completeness.MissingError
	require.ErrorIs(t, err, company.ErrMissingGSTIN)
	require.ErrorAs(t, err, &miss)
	require.Equal(t, "gstin", miss.Field)
	require.Equal(t, "Medisun", miss.RecordName)
	require.Zero(t, r.reads)
}

// A job worker in the company's state is taxed CGST + SGST; in another state IGST.
func TestItc04_RatesFollowTheCompanysState(t *testing.T) {
	t.Parallel()
	r := &itc04Reader{out: query.Itc04{Sent: []query.Itc04Sent{
		{StateCode: "27", GSTRateBps: 1800}, {StateCode: "29", GSTRateBps: 1800},
	}}}
	h := query.NewItc04Handler(r, companyFacts{gst: company.GST{ID: "t-1", Name: "Medisun", StateCode: "27"}})

	got, err := h.Handle(t.Context(), itc04Query())

	require.NoError(t, err)
	require.NotZero(t, got.Sent[0].Rates.CGSTBps)
	require.Zero(t, got.Sent[0].Rates.IGSTBps)
	require.NotZero(t, got.Sent[1].Rates.IGSTBps)
}

// receiptPages, billPages and challanPages record the filter each list read was asked with.
type receiptPages struct {
	query.ReceiptReader
	asked *[]query.ReceiptFilter
}

func (r receiptPages) ListPage(_ context.Context, _ tenancy.ID, f query.ReceiptFilter, _ query.Page) (pagination.Page[query.ReceiptRow], error) {
	*r.asked = append(*r.asked, f)
	return pagination.Page[query.ReceiptRow]{}, nil
}

type billPages struct {
	query.BillReader
	asked *[]query.BillFilter
}

func (r billPages) ListPage(_ context.Context, _ tenancy.ID, f query.BillFilter, _ query.Page) (pagination.Page[query.BillRow], error) {
	*r.asked = append(*r.asked, f)
	return pagination.Page[query.BillRow]{}, nil
}

type challanPages struct {
	query.JobWorkReader
	asked *[]query.ChallanFilter
}

func (r challanPages) ListPage(_ context.Context, _ tenancy.ID, f query.ChallanFilter, _ query.Page) (pagination.Page[query.ChallanRow], error) {
	*r.asked = append(*r.asked, f)
	return pagination.Page[query.ChallanRow]{}, nil
}

func TestListReceipts_StatusFilter(t *testing.T) {
	t.Parallel()
	var asked []query.ReceiptFilter
	h := query.NewListReceiptsHandler(receiptPages{asked: &asked})
	list := func(f query.ReceiptFilter) error {
		_, err := h.Handle(t.Context(), query.ListReceiptsQuery{TenantID: "t", Filter: f})
		return err
	}
	require.ErrorIs(t, list(query.ReceiptFilter{Status: "lost"}), query.ErrInvalidFilter)
	for _, status := range []string{"pending", "failed", "cancelling", "cancelled"} {
		require.NoError(t, list(query.ReceiptFilter{ToBill: true, Status: status}), status)
	}
	require.Empty(t, asked, "only a received receipt is ever to bill: nothing is read")

	require.NoError(t, list(query.ReceiptFilter{ToBill: true, Status: "received"}))
	require.NoError(t, list(query.ReceiptFilter{Status: "cancelled"}))
	require.Equal(t, []query.ReceiptFilter{{ToBill: true}, {Status: "cancelled"}}, asked)
}

func TestListBills_StatusFilter(t *testing.T) {
	t.Parallel()
	var asked []query.BillFilter
	h := query.NewListBillsHandler(billPages{asked: &asked})
	list := func(status string) error {
		_, err := h.Handle(t.Context(), query.ListBillsQuery{TenantID: "t", Status: status})
		return err
	}
	require.ErrorIs(t, list("paid"), query.ErrInvalidFilter)
	require.Empty(t, asked)
	for _, status := range []string{"", "live", "cancelled"} {
		require.NoError(t, list(status), status)
	}
	require.Equal(t, []query.BillFilter{{}, {Status: "live"}, {Status: "cancelled"}}, asked)
}

func TestListChallans_ReturnDue(t *testing.T) {
	t.Parallel()
	var asked []query.ChallanFilter
	h := query.NewListChallansHandler(challanPages{asked: &asked})
	today := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	list := func(returnDue string) error {
		_, err := h.Handle(t.Context(), query.ListChallansQuery{TenantID: "t", ReturnDue: returnDue, Today: today})
		return err
	}
	require.ErrorIs(t, list("late"), query.ErrInvalidFilter)
	require.Empty(t, asked)
	require.NoError(t, list(""))
	require.NoError(t, list("soon"))
	require.NoError(t, list("overdue"))
	lastDue := today.AddDate(-1, 0, 0) // sent on this day, the inputs are due back today
	require.Equal(t, []query.ChallanFilter{
		{},
		{OpenOnly: true, SentAfter: lastDue, SentBy: today.AddDate(0, 0, 30).AddDate(-1, 0, 0)},
		{OpenOnly: true, SentBy: lastDue},
	}, asked)
}

// scanned answers a fixed scan: what a walk that stopped at its budget gives.
type scanned struct{ scan query.PaymentScan }

func (scanned) SupplierIDsByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

func (s scanned) ListPage(context.Context, tenancy.ID, query.PaymentFilter, listquery.Sort, pagination.Cursor, int) (query.PaymentScan, error) {
	return s.scan, nil
}

// A walk that spent its scan budget before the page filled is a short page, even an empty one, that says there is more and whose cursor
// stands on the last key the walk scanned: the client asks again from there.
const walkTenant = tenancy.ID("0193a1b2-0000-7000-8000-0000000000aa")

func TestListPayments_AShortPageResumesAfterTheLastKeyScanned(t *testing.T) {
	t.Parallel()
	sort := listquery.Sort{Key: "date", Dir: listquery.Desc}
	resume := &query.PaymentRow{ID: "0197f000-0000-7000-8000-000000000009", PaidOn: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)}
	page, err := query.NewListPaymentsHandler(scanned{query.PaymentScan{Resume: resume}}).Handle(t.Context(), query.ListPaymentsQuery{TenantID: walkTenant, Sort: sort, PageSize: 50})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.True(t, page.HasMore)
	cur := bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListPurchasePayments, walkTenant), sort.String(), pagination.ValueTime)
	require.Equal(t, resume.ID, cur.ID)
	require.True(t, cur.SortValue.Equal(resume.PaidOn))
}

type manyMaterials struct {
	query.MaterialReader
	total int
}

func (r manyMaterials) Options(_ context.Context, _ tenancy.ID, _ string, limit int) ([]query.MaterialOption, error) {
	return make([]query.MaterialOption, min(r.total, limit)), nil
}

// A picker that holds only part of the list says so, and the caller narrows it by typing.
func TestMaterialOptionsHandler_SaysWhenTheListIsCut(t *testing.T) {
	t.Parallel()
	for total, cut := range map[int]bool{query.OptionsLimit: false, query.OptionsLimit + 1: true} {
		got, err := query.NewMaterialOptionsHandler(manyMaterials{total: total}).Handle(t.Context(), query.MaterialOptionsQuery{})
		require.NoError(t, err)
		require.Len(t, got.Items, query.OptionsLimit)
		require.Equal(t, cut, got.Truncated, "%d materials", total)
	}
}

// manyBalances answers as many rows as it is asked for, up to n.
type manyBalances struct {
	query.JobWorkReader
	n int
}

func (m manyBalances) Balances(_ context.Context, _ tenancy.ID, _ string, limit int) ([]query.BalanceRow, error) {
	return make([]query.BalanceRow, min(m.n, limit)), nil
}

func TestJobWorkBalances_SaysWhenTheListIsCut(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]bool{query.BalancesLimit: false, query.BalancesLimit + 1: true} {
		got, err := query.NewJobWorkBalancesHandler(manyBalances{n: n}).Handle(t.Context(), query.JobWorkBalancesQuery{})
		require.NoError(t, err)
		require.Len(t, got.Rows, query.BalancesLimit)
		require.Equal(t, want, got.Truncated, "%d rows", n)
	}
}
