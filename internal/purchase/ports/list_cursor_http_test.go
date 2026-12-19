package ports_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// Every purchase list's cursor is bound to the list's filters: minted under one filter and replayed under another it
// is 400 invalid_cursor. Under the same filter it decodes, and the request is refused only for its page size.
func TestPurchaseHTTP_ListCursorIsBoundToTheFilters(t *testing.T) {
	t.Parallel()
	sup, other := uuid.NewString(), uuid.NewString()
	tid := creditTenant
	pu := permission.IdentityPermissions.Purchase
	perms := []string{pu.Suppliers.Read, pu.Orders.Read, pu.Bills.Read, pu.Payments.Read, pu.Materials.Read, pu.JobWork.Read}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), app.Application{Now: func() time.Time { return creditNow }},
		permVerifier{perms: perms}, stubStampValidator{}, testExporter())

	challans := func(worker, due string) pagination.Binding {
		f, err := query.ListChallansQuery{JobWorker: worker, ReturnDue: due, Today: creditNow}.Filter()
		require.NoError(t, err)
		return f.Filtered(pagination.BindTenant(pagination.ListPurchaseJobWork, tid), "")
	}
	for name, c := range map[string]struct {
		minted       pagination.Binding
		same, others []string
	}{
		"suppliers": {query.SupplierFilter{Active: "active"}.Filtered(pagination.BindTenant(pagination.ListPurchaseSuppliers, tid), "acme"), []string{"suppliers?active=active&q=acme"},
			[]string{"suppliers?active=inactive&q=acme", "suppliers?active=active&q=acne", "suppliers?active=active&q=acme&kind=packing"}},
		"statement": {query.StatementFiltered(pagination.BindTenant(pagination.ListPurchaseStatement, tid), sup), []string{"suppliers/" + sup + "/ledger-entries"}, []string{"suppliers/" + other + "/ledger-entries"}},
		"materials": {query.MaterialsFiltered(pagination.BindTenant(pagination.ListPurchaseMaterials, tid), "active"), []string{"materials?active=active"}, []string{"materials?active=inactive", "materials"}},
		"movements": {query.MovementsFiltered(pagination.BindTenant(pagination.ListPurchaseMaterialMoves, tid), sup), []string{"materials/" + sup + "/movements"}, []string{"materials/" + other + "/movements"}},
		"orders": {query.OrdersFiltered(pagination.BindTenant(pagination.ListPurchaseOrders, tid), []string{"draft"}, sup, ""), []string{"orders?view=draft&supplier_id=" + sup},
			[]string{"orders?view=placed&supplier_id=" + sup, "orders?view=draft&supplier_id=" + other, "orders"}},
		"receipts": {query.ReceiptFilter{Status: "pending"}.Filtered(pagination.BindTenant(pagination.ListPurchaseReceipts, tid), ""), []string{"goods-receipts?status=pending"},
			[]string{"goods-receipts?status=failed", "goods-receipts?status=pending&to_bill=true", "goods-receipts?status=pending&supplier_id=" + sup}},
		"bills": {query.BillFilter{Status: "live"}.Filtered(pagination.BindTenant(pagination.ListPurchaseBills, tid), ""), []string{"bills?status=live"},
			[]string{"bills?status=cancelled", "bills?status=live&supplier_id=" + sup, "bills?status=live&q=B-1"}},
		"payables": {query.PayablesFilter{Bucket: "not_due", Today: creditNow.Truncate(24 * time.Hour)}.Filtered(pagination.BindTenant(pagination.ListPurchasePayables, tid)),
			[]string{"payables?bucket=not_due&as_of=" + creditNow.Format(time.DateOnly)},
			[]string{"payables?bucket=over_60&as_of=" + creditNow.Format(time.DateOnly), "payables", "payables?bucket=not_due&as_of=2020-01-01"}},
		"payments": {query.PaymentFilter{Statuses: []string{"applied"}}.Filtered(pagination.BindTenant(pagination.ListPurchasePayments, tid), ""), []string{"payments?status=applied"},
			[]string{"payments", "payments?status=cancelled", "payments?status=applied&method=neft", "payments?status=applied&q=acme", "payments?status=applied&paid_from=2026-01-01"}},
		"credit applications": {query.CreditApplicationFilter{PartyID: sup}.Filtered(pagination.BindTenant(pagination.ListPurchaseCreditApps, tid)), []string{"credit-applications?party_id=" + sup},
			[]string{"credit-applications?party_id=" + other, "credit-applications?source_id=" + sup}},
		"debit notes": {query.DebitNotesFiltered(pagination.BindTenant(pagination.ListPurchaseDebitNotes, tid), sup, ""), []string{"debit-notes?supplier_id=" + sup},
			[]string{"debit-notes", "debit-notes?supplier_id=" + other}},
		"job work": {challans("", query.ReturnDueSoon), []string{"job-work-challans?return_due=soon"},
			[]string{"job-work-challans?return_due=overdue", "job-work-challans?open=true", "job-work-challans", "job-work-challans?return_due=soon&job_worker_id=" + sup}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cursor, err := pagination.Encode(pagination.Cursor{ID: uuid.NewString(), SortValue: creditNow}, c.minted)
			require.NoError(t, err)
			get := func(path string, extra string) string {
				sepr := "?"
				for _, r := range path {
					if r == '?' {
						sepr = "&"
					}
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/purchase/"+path+sepr+"cursor="+cursor+extra, nil)
				req.Header.Set("Authorization", "Bearer t")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", path, rec.Body.String())
				return rec.Body.String()
			}
			for _, path := range c.same {
				require.NotContains(t, get(path, "&page_size=x"), "invalid_cursor", path)
			}
			for _, path := range c.others {
				require.Contains(t, get(path, ""), "invalid_cursor", path)
			}
		})
	}
}
