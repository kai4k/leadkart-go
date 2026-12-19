package ports_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// creditReads answers the credit reads from fixed rows and records the list filter it was asked for.
type creditReads struct {
	rows     []query.CreditApplicationRow
	credits  []query.SupplierCredit
	payments []query.PaymentRow
	filter   *query.CreditApplicationFilter
}

func (c creditReads) ListPage(_ context.Context, _ tenant.ID, f query.CreditApplicationFilter, _ query.Page) (pagination.Page[query.CreditApplicationRow], error) {
	*c.filter = f
	return pagination.Page[query.CreditApplicationRow]{Items: c.rows}, nil
}

func (c creditReads) SupplierCredits(context.Context, tenant.ID, string) ([]query.SupplierCredit, error) {
	return c.credits, nil
}

// paymentRows answers the payment list.
type paymentRows []query.PaymentRow

func (p paymentRows) ListPage(context.Context, tenant.ID, query.PaymentFilter, listquery.Sort, pagination.Cursor, int) (query.PaymentScan, error) {
	return query.PaymentScan{Rows: p}, nil
}

func (paymentRows) SupplierIDsByName(context.Context, tenant.ID, string, int) ([]string, error) {
	return nil, nil
}

// creditReadRig is Purchase's credit reads over fixed rows, served to a member holding perms.
type creditReadRig struct {
	mux      *http.ServeMux
	supplier supplier.ID
	filter   query.CreditApplicationFilter
}

func newCreditReadRig(t *testing.T, reads creditReads, perms ...string) *creditReadRig {
	t.Helper()
	r := &creditReadRig{}
	reads.filter = &r.filter
	suppliers := suppliertest.NewFakeRepository()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(uuid.NewString()), TenantID: creditTenant, Actor: creditMember,
		Details: supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "29"}, Now: creditNow})
	require.NoError(t, err)
	require.NoError(t, suppliers.Add(t.Context(), s))
	r.supplier = s.ID()
	a := app.Application{Now: func() time.Time { return creditNow }, Queries: app.Queries{
		ListCreditApplications: query.NewListCreditApplicationsHandler(reads),
		GetSupplierCredits:     query.NewGetSupplierCreditsHandler(suppliers, reads),
		ListPayments:           query.NewListPaymentsHandler(paymentRows(reads.payments)),
	}}
	r.mux = http.NewServeMux()
	ports.AddRoutes(r.mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: perms}, stubStampValidator{}, testExporter())
	return r
}

func (r *creditReadRig) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

// The credit-application list is a payments read: purchase.payments.read, and nothing less.
func TestPurchaseHTTP_CreditApplicationListNeedsPaymentsRead(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	path := "/api/v1/purchase/credit-applications?party_id=" + uuid.NewString()
	for _, perms := range [][]string{nil, {pu.Bills.Read, pu.Suppliers.Read}} {
		rec := newCreditReadRig(t, creditReads{}, perms...).get(t, path)
		require.Equal(t, http.StatusForbidden, rec.Code, "%v: %s", perms, rec.Body.String())
	}
	rec := newCreditReadRig(t, creditReads{}, pu.Payments.Read).get(t, path)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"items": [], "has_more": false}`, rec.Body.String())
}

// The list takes exactly one of party_id, source_id and target_id (400 invalid_filter); an id that is no UUID is 400
// invalid_id, the purchase query-id convention; an upper-case id reaches the reader canonical.
func TestPurchaseHTTP_CreditApplicationListTakesExactlyOneFilter(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for query, code := range map[string]string{
		"":                                      "invalid_filter",
		"?party_id=" + id + "&source_id=" + id:  "invalid_filter",
		"?source_id=" + id + "&target_id=" + id: "invalid_filter",
		"?target_id=not-a-uuid":                 "invalid_id",
	} {
		rec := newCreditReadRig(t, creditReads{}, permission.IdentityPermissions.Purchase.Payments.Read).get(t, "/api/v1/purchase/credit-applications"+query)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%q: %s", query, rec.Body.String())
		require.Equal(t, code, refusalOf(t, rec).Error, query)
	}
	r := newCreditReadRig(t, creditReads{}, permission.IdentityPermissions.Purchase.Payments.Read)
	rec := r.get(t, "/api/v1/purchase/credit-applications?source_id="+strings.ToUpper(id))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, query.CreditApplicationFilter{SourceID: id}, r.filter)
}

// Each entry answers its documents' numbers as people know them (a payment's and a debit note's series number, a
// bill's invoice number, an opening payable's own), what it reverses or what reverses it, and its author: the member,
// or created_by_support for LeadKart's operator person, whose id is never answered.
func TestPurchaseHTTP_CreditApplicationListRows(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	member, operator := uuid.NewString(), uuid.NewString()
	party, pay, note, bill, owed := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	app1, rev1, app2 := uuid.NewString(), uuid.NewString(), uuid.NewString()
	rows := []query.CreditApplicationRow{
		{ID: rev1, PartyID: party, SourceKind: creditapplication.SourcePayment, SourceID: pay, SourceSeq: 4, TargetKind: creditapplication.TargetBill,
			TargetID: bill, TargetRef: "INV/77", AmountPaise: 3_000, AppliedOn: day, ReversesID: app1, Reason: "wrong bill", CreatedAt: at,
			Author: creditapplication.Author{OperatorPersonID: operator}},
		{ID: app2, PartyID: party, SourceKind: creditapplication.SourceDebitNote, SourceID: note, SourceSeq: 2, TargetKind: creditapplication.TargetOpening,
			TargetID: owed, TargetRef: "OLD-7", AmountPaise: 1_000, AppliedOn: day, CreatedAt: at, Author: creditapplication.Author{MembershipID: membership.ID(member)}},
		{ID: app1, PartyID: party, SourceKind: creditapplication.SourceOpening, SourceID: owed, SourceRef: "ADV-1", TargetKind: creditapplication.TargetBill,
			TargetID: bill, TargetRef: "INV/77", AmountPaise: 3_000, AppliedOn: day, ReversedByID: rev1, CreatedAt: at,
			Author: creditapplication.Author{MembershipID: membership.ID(member)}},
	}

	rec := newCreditReadRig(t, creditReads{rows: rows}, permission.IdentityPermissions.Purchase.Payments.Read).
		get(t, "/api/v1/purchase/credit-applications?party_id="+party)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), operator, "the operator person's id is never answered")
	require.JSONEq(t, `{"has_more": false, "items": [
		{"id": "`+rev1+`", "party_id": "`+party+`", "source_kind": "payment", "source_id": "`+pay+`", "source_number": "PAY-0004",
		 "target_kind": "bill", "target_id": "`+bill+`", "target_number": "INV/77", "amount_paise": 3000, "applied_on": "2026-12-14",
		 "reverses_id": "`+app1+`", "reason": "wrong bill", "created_at": "2026-12-14T09:00:00Z", "created_by_support": true},
		{"id": "`+app2+`", "party_id": "`+party+`", "source_kind": "debit_note", "source_id": "`+note+`", "source_number": "DN-0002",
		 "target_kind": "opening", "target_id": "`+owed+`", "target_number": "OLD-7", "amount_paise": 1000, "applied_on": "2026-12-14",
		 "reason": "", "created_at": "2026-12-14T09:00:00Z", "created_by_membership_id": "`+member+`", "created_by_support": false},
		{"id": "`+app1+`", "party_id": "`+party+`", "source_kind": "opening", "source_id": "`+owed+`", "source_number": "ADV-1",
		 "target_kind": "bill", "target_id": "`+bill+`", "target_number": "INV/77", "amount_paise": 3000, "applied_on": "2026-12-14",
		 "reversed_by_id": "`+rev1+`", "reason": "", "created_at": "2026-12-14T09:00:00Z", "created_by_membership_id": "`+member+`",
		 "created_by_support": false}
	]}`, rec.Body.String())
}

// A supplier's credits are money: purchase.bills.read or purchase.payments.read, as its statement
// (/ledger-entries), never the supplier master's read. They answer each credit with its number and date, oldest
// first, and the credit to apply; an unknown supplier is 404, a supplierId that is no UUID 400 invalid_id.
func TestPurchaseHTTP_SupplierCredits(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	pay, note, opening := uuid.NewString(), uuid.NewString(), uuid.NewString()
	reads := creditReads{credits: []query.SupplierCredit{
		{SourceKind: creditapplication.SourcePayment, SourceID: pay, NumberSeq: 9, Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), AvailablePaise: 3_000},
		{SourceKind: creditapplication.SourceDebitNote, SourceID: note, NumberSeq: 3, CreatedAt: time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC), AvailablePaise: 700},
		{SourceKind: creditapplication.SourceOpening, SourceID: opening, Number: "PMT-9", Date: time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC), AvailablePaise: 2_000},
	}}
	path := func(r *creditReadRig) string { return "/api/v1/purchase/suppliers/" + r.supplier.String() + "/credits" }

	denied := newCreditReadRig(t, reads, pu.Suppliers.Read)
	require.Equal(t, http.StatusForbidden, denied.get(t, path(denied)).Code)
	for _, perm := range []string{pu.Bills.Read, pu.Payments.Read} {
		r := newCreditReadRig(t, reads, perm)
		rec := r.get(t, path(r))
		require.Equal(t, http.StatusOK, rec.Code, "%s: %s", perm, rec.Body.String())
		require.JSONEq(t, `{"credit_to_apply_paise": 5700, "credits": [
			{"source_kind": "opening", "source_id": "`+opening+`", "number": "PMT-9", "date": "2026-03-05", "available_paise": 2000},
			{"source_kind": "payment", "source_id": "`+pay+`", "number": "PAY-0009", "date": "2026-12-01", "available_paise": 3000},
			{"source_kind": "debit_note", "source_id": "`+note+`", "number": "DN-0003", "date": "2026-12-02", "available_paise": 700}
		]}`, rec.Body.String())
	}

	r := newCreditReadRig(t, reads, pu.Payments.Read)
	rec := r.get(t, "/api/v1/purchase/suppliers/"+uuid.NewString()+"/credits")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Equal(t, "supplier_not_found", refusalOf(t, rec).Error)
	rec = r.get(t, "/api/v1/purchase/suppliers/not-a-uuid/credits")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Equal(t, "invalid_id", refusalOf(t, rec).Error)
}

// A cancelled payment stays in the payment list with its cancelled_at; one that stands answers cancelled_at null.
func TestPurchaseHTTP_PaymentListRowsCarryCancelledAt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	reads := creditReads{payments: []query.PaymentRow{
		{ID: uuid.NewString(), Number: 2, AmountPaise: 5_000, Method: "neft", PaidOn: creditPaidOn, OnAccountPaise: 5_000, CreatedAt: creditNow, CancelledAt: &at},
		{ID: uuid.NewString(), Number: 1, AmountPaise: 3_000, Method: "neft", PaidOn: creditPaidOn, OnAccountPaise: 3_000, CreatedAt: creditNow},
	}}
	rec := newCreditReadRig(t, reads, permission.IdentityPermissions.Purchase.Payments.Read).get(t, "/api/v1/purchase/payments")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Items, 2)
	require.Equal(t, "2026-12-14T09:30:00Z", got.Items[0]["cancelled_at"])
	cancelled, present := got.Items[1]["cancelled_at"]
	require.True(t, present, "a standing payment answers cancelled_at")
	require.Nil(t, cancelled)
}

// capturingPayments answers no rows and keeps what the list asked for.
type capturingPayments struct {
	filter *query.PaymentFilter
	sort   *listquery.Sort
	suppl  []string
	got    *int
	rows   []query.PaymentRow // what a read answers (at most its limit); none by default
}

func (c capturingPayments) ListPage(_ context.Context, _ tenant.ID, f query.PaymentFilter, s listquery.Sort, _ pagination.Cursor, limit int) (query.PaymentScan, error) {
	*c.filter, *c.sort = f, s
	*c.got++
	return query.PaymentScan{Rows: c.rows[:min(limit, len(c.rows))]}, nil
}

func (c capturingPayments) SupplierIDsByName(context.Context, tenant.ID, string, int) ([]string, error) {
	return c.suppl, nil
}

// ADR 0089: the payments list reads its query through its spec: the sort and the filters reach the reader, the answer names the
// sort applied, and a refusal is a 400 with the framework's code before any read.
func TestPurchaseHTTP_PaymentListParsesItsQuery(t *testing.T) {
	t.Parallel()
	var f query.PaymentFilter
	var s listquery.Sort
	var reads int
	c := capturingPayments{filter: &f, sort: &s, got: &reads, suppl: []string{uuid.NewString()}}
	a := app.Application{Now: func() time.Time { return creditNow }, Queries: app.Queries{ListPayments: query.NewListPaymentsHandler(c)}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Payments.Read}}, stubStampValidator{}, testExporter())
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := get("/api/v1/purchase/payments?sort=amount:asc&status=cancelled&status=applied&method=upi&paid_from=2026-12-01&paid_to=2026-12-10&q=Pay-12")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body struct {
		Sort string `json:"sort"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "amount:asc", body.Sort)
	require.Equal(t, "amount:asc", s.String())
	require.ElementsMatch(t, []string{"cancelled", "applied"}, f.Statuses)
	require.Equal(t, []string{"upi"}, f.Methods)
	require.Equal(t, "2026-12-01", f.PaidFrom.Format(time.DateOnly))
	require.Equal(t, "2026-12-10", f.PaidTo.Format(time.DateOnly))
	require.NotNil(t, f.Search)
	require.Equal(t, "PAY-12", f.Search.NumberPrefix)
	require.Equal(t, "pay-12", f.Search.ReferencePrefix)
	require.Len(t, f.Search.SupplierIDs, 1)

	require.NoError(t, json.Unmarshal(get("/api/v1/purchase/payments").Body.Bytes(), &body))
	require.Equal(t, "date:desc", body.Sort, "the default sort is answered")

	reads = 0
	for _, tc := range []struct{ path, code string }{
		{"?sort=supplier:asc", "invalid_sort"},
		{"?status=paid", "invalid_filter"},
		{"?method=card", "invalid_filter"},
		{"?paid_from=yesterday", "invalid_paid_from"},
		{"?paid_from=2026-12-10&paid_to=2026-12-01", "invalid_paid_range"},
		{"?q=a", "search_query_too_short"},
		{"?cursor=" + url.QueryEscape("not-a-cursor"), "invalid_cursor"},
		{"?supplier_id=nope", "invalid_id"},
	} {
		rec := get("/api/v1/purchase/payments" + tc.path)
		require.Equal(t, http.StatusBadRequest, rec.Code, tc.path+" "+rec.Body.String())
		require.Equal(t, tc.code, refusalOf(t, rec).Error, tc.path)
	}
	require.Zero(t, reads, "a refused query reads nothing")
}

// tooBroadPayments names more suppliers than a list may filter by.
type tooBroadPayments struct{ manySuppliers bool }

func (c tooBroadPayments) SupplierIDsByName(_ context.Context, _ tenant.ID, _ string, limit int) ([]string, error) {
	if !c.manySuppliers {
		return nil, nil
	}
	out := make([]string, limit)
	for i := range out {
		out[i] = uuid.NewString()
	}
	return out, nil
}

func (c tooBroadPayments) ListPage(context.Context, tenant.ID, query.PaymentFilter, listquery.Sort, pagination.Cursor, int) (query.PaymentScan, error) {
	return query.PaymentScan{}, nil
}

// A typed text that names too many suppliers is a 400 search_too_broad, never a 500 and never a truncated list (a text that starts many numbers is
// no refusal: the walk answers a short page with more to come).
func TestPurchaseHTTP_PaymentListRefusesASearchThatIsTooBroad(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]tooBroadPayments{"suppliers": {manySuppliers: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := app.Application{Now: func() time.Time { return creditNow }, Queries: app.Queries{ListPayments: query.NewListPaymentsHandler(c)}}
			mux := http.NewServeMux()
			ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Payments.Read}}, stubStampValidator{}, testExporter())
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/purchase/payments?q=su", strings.NewReader(""))
			req.Header.Set("Authorization", "Bearer t")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			var got struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, "search_too_broad", got.Error)
		})
	}
}

// Review n3 and LF-SB-2: a payments cursor is bound to the payments list and the tenant it was issued for: the harness's tenant gets its own cursor
// served, and a cursor of another tenant or another list is 400 invalid_cursor before any read.
func TestPurchaseHTTP_PaymentListRefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	const mine = "0193a1b2-0000-7000-8000-0000000000aa" // permVerifier's tenant
	var f query.PaymentFilter
	var s listquery.Sort
	var reads int
	paid := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	two := []query.PaymentRow{{ID: uuid.NewString(), PaidOn: paid}, {ID: uuid.NewString(), PaidOn: paid.Add(-24 * time.Hour)}} // a page of one has a next page
	a := app.Application{Now: func() time.Time { return creditNow }, Queries: app.Queries{ListPayments: query.NewListPaymentsHandler(capturingPayments{filter: &f, sort: &s, got: &reads, rows: two})}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Payments.Read}}, stubStampValidator{}, testExporter())
	get := func(cursor string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/purchase/payments?page_size=1&cursor="+url.QueryEscape(cursor), strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	bindtest.ForTenant(t, pagination.ListPurchasePayments, tenant.ID(mine),
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "date:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
	require.Equal(t, 3, reads, "only the cursors of its own tenant read: the one the test sealed, the first page and the one that page issued")
}
