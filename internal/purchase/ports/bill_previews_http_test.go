package ports_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt/goodsreceipttest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

type previewCompany struct{}

func (previewCompany) CompanyGST(_ context.Context, id tenant.ID) (company.GST, error) {
	return company.GST{ID: id.String(), StateCode: "29"}, nil
}

func (previewCompany) PurchaseTolerances(context.Context, tenant.ID) (command.Tolerances, error) {
	return command.Tolerances{InvoiceTotalTolerancePaise: 100}, nil
}

// previewSend posts body to the preview route of a company with one registered supplier in its state and
// one received receipt of 60 units at 5000 paise, 5% GST.
func previewSend(t *testing.T, perm, body string) (*httptest.ResponseRecorder, string, string) {
	t.Helper()
	suppliers, receipts := suppliertest.NewFakeRepository(), goodsreceipttest.NewFakeRepository()
	sup, grn := uuid.NewString(), uuid.NewString()
	suppliers.Suppliers[supplier.ID(sup)] = supplier.UnmarshalFromDB(supplier.Snapshot{ID: supplier.ID(sup), TenantID: creditTenant, Active: true,
		Details: supplier.Details{Name: "Sun Remedies", StateCode: "29", GSTIN: "29AAAPL1234C1Z5"}})
	receipts.Receipts[goodsreceipt.ID(grn)] = goodsreceipt.UnmarshalFromDB(goodsreceipt.Snapshot{ID: goodsreceipt.ID(grn), TenantID: creditTenant,
		SupplierID: sup, Status: goodsreceipt.StatusReceived, Lines: []goodsreceipt.Line{{LineNo: 1, Kind: goodsreceipt.LineProduct,
			ItemID: uuid.NewString(), Description: "Medicine", GSTRateBps: 500, RatePaise: 5000, ReceivedQty: 60}}})
	a := app.Application{Now: func() time.Time { return creditNow }, Commands: app.Commands{
		PreviewBill: command.NewPreviewBillHandler(passThrough{}, receipts, suppliers, previewCompany{}, previewCompany{})}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: []string{perm}}, stubStampValidator{}, testExporter())
	body = strings.NewReplacer("$sup", sup, "$grn", grn).Replace(body)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/purchase/bill-previews", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec, sup, grn
}

func TestPostBillPreview_TotalsAHalfFilledDraft(t *testing.T) {
	t.Parallel()
	rec, _, grn := previewSend(t, permission.IdentityPermissions.Purchase.Bills.Manage,
		`{"supplier_id":"$sup","invoice_no":"","bill_date":"","lines":[{"grn_id":"$grn","grn_line_no":1,"qty":7},{"grn_id":"","grn_line_no":0,"qty":0}],"charges":[{"kind":"freight","amount_paise":0}]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out ports.BillPreviewDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Len(t, out.Lines, 1)
	require.Equal(t, grn, out.Lines[0].GRNID)
	require.EqualValues(t, 35000, out.Lines[0].TaxablePaise)
	require.EqualValues(t, 875, out.Lines[0].CGSTPaise)
	require.EqualValues(t, 36750, out.TotalPaise)
	require.EqualValues(t, 36750, out.ComputedTotalPaise)
	require.EqualValues(t, 100, out.InvoiceTotalTolerancePaise)
	require.Nil(t, out.InvoiceTotalWithinTolerance)
	require.True(t, out.ITCEligible)
	require.Contains(t, rec.Body.String(), `"charges":[]`)
}

func TestPostBillPreview_Refusals(t *testing.T) {
	t.Parallel()
	manage := permission.IdentityPermissions.Purchase.Bills.Manage
	rec, _, _ := previewSend(t, permission.IdentityPermissions.Purchase.Bills.Read, `{"supplier_id":"$sup"}`)
	require.Equal(t, http.StatusForbidden, rec.Code, "previewing is entering: the same permission as posting")
	rec, _, _ = previewSend(t, manage, `{"supplier_id":""}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	rec, _, _ = previewSend(t, manage, `{"supplier_id":"$sup","lines":[{"grn_id":"nope","grn_line_no":1,"qty":1}]}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
}
