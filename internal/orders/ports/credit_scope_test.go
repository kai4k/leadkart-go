package ports

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
)

// ADR 0075: every credit write of a caller who sees only their own leads answers 404 for a customer, a receipt or a
// refund outside them, before any 409 or 422 (the dates are missing), and no command runs (none is wired: a 500).
func TestOrdersHTTP_CreditWritesOutsideTheLeadScopeAre404(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	lead := uuid.NewString()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	by := memberid.ID(uuid.NewString())
	receipts, refunds := receipttest.NewFakeRepository(), advancerefundtest.NewFakeRepository()
	r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: tid, NumberSeq: 1, CustomerLeadID: lead,
		AmountPaise: 1_000, Method: payment.MethodUPI, ReceivedOn: now.Truncate(24 * time.Hour), By: by, Now: now})
	require.NoError(t, err)
	require.NoError(t, receipts.Add(t.Context(), r))
	refund, err := advancerefund.New(advancerefund.NewInput{ID: advancerefund.ID(uuid.NewString()), TenantID: tid, NumberSeq: 1,
		CustomerLeadID: lead, ReceiptID: r.ID(), AmountPaise: 100, Method: payment.MethodUPI, PaidOn: now.Truncate(24 * time.Hour),
		Author: creditapplication.Author{MembershipID: by}, Now: now})
	require.NoError(t, err)
	require.NoError(t, refunds.Add(t.Context(), refund))

	leads := oneLead{id: lead} // assigned to nobody the caller sees
	a := app.Application{Leads: leads, LeadTeam: noTeam{}}
	a.Queries.GetReceipt = query.NewGetReceiptHandler(receipts, refunds, receipteffecttest.NewFakeRepository(), ordertest.NewFakeRepository(), leads,
		query.ReceiptCancelOfferHandler{})
	a.Queries.CreditRecordScope = query.NewCreditRecordScopeHandler(creditapplicationtest.NewFakeRepository(), refunds, leads)
	p := permission.IdentityPermissions.Orders
	rep := []string{p.Payments.Record, p.Payments.Read, p.Orders.Read}

	receiptPath := "/api/v1/orders/receipts/" + r.ID().String()
	for _, c := range []struct{ path, body, code string }{
		{"/api/v1/orders/receipts", fmt.Sprintf(`{"customer_lead_id":%q,"amount_paise":1000,"method":"upi"}`, lead), "lead_not_found"},
		{"/api/v1/orders/credit-applications", fmt.Sprintf(`{"party_id":%q,"source_kind":"receipt","source_id":%q,
			"applications":[{"target_kind":"opening","target_id":%q,"amount_paise":100}]}`, lead, r.ID(), uuid.NewString()), "lead_not_found"},
		{"/api/v1/orders/cheques", fmt.Sprintf(`{"customer_lead_id":%q,"number":"000123","amount_paise":1000,"cheque_date":"2026-12-01","received_on":"2026-12-01"}`, lead), "lead_not_found"},
		{"/api/v1/orders/cheque-series", fmt.Sprintf(`{"customer_lead_id":%q,"received_on":"2026-12-01","cheques":[{"number":"000124","cheque_date":"2026-12-01","amount_paise":1000}]}`, lead), "lead_not_found"},
		{receiptPath + "/cancellations", `{"reason":"wrong bill"}`, "receipt_not_found"},
		{receiptPath + "/cancellations/retry", `{}`, "receipt_not_found"},
		{receiptPath + "/refunds", `{"amount_paise":100,"method":"upi"}`, "receipt_not_found"},
		{"/api/v1/orders/advance-refunds/" + refund.ID().String() + "/reversals", `{"reason":"paid twice"}`, "advance_refund_not_found"},
		{"/api/v1/orders/credit-applications/" + uuid.NewString() + "/reversals", `{"reason":"wrong bill"}`, "credit_application_not_found"},
	} {
		rec := routedAs(t, a, tid, rep, http.MethodPost, c.path, c.body)
		require.Equal(t, http.StatusNotFound, rec.Code, "POST %s: %s", c.path, rec.Body)
		var got struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, c.code, got.Error, "POST %s", c.path)
	}
}
