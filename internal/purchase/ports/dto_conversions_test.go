package ports

import (
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Review m2: an opening payable has no LeadKart number, so its payables row answers an empty `number` (a
// bill its BILL- number); the old books' number travels as `invoice_no`.
func TestPayableRowDto_AnOpeningPayableHasNoNumber(t *testing.T) {
	t.Parallel()
	opening := payableRowDto(query.PayableRow{Kind: query.PayableOpeningBill, InvoiceNo: "OLD-7"})
	require.Empty(t, opening.Number)
	require.Equal(t, "OLD-7", opening.InvoiceNo)
	bill := payableRowDto(query.PayableRow{Kind: query.PayableBill, Number: 7})
	require.NotEmpty(t, bill.Number)
}

// X4E-5: a pending document is stalled once Inventory has not answered for the saga's five minutes, derived from the
// clock; a settled one never is, and only a failed document carries its failure.
func TestSagaRows_StalledIsDerivedFromTheClockAndFailureOnlyWhenFailed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	asked := now.Add(-messaging.SagaStallAfter)

	pending := receiptRowDto(now)(query.ReceiptRow{Status: "pending", RequestedAt: asked})
	require.True(t, pending.Stalled, "five minutes without an answer is stalled")
	require.Nil(t, pending.Failure)
	require.False(t, receiptRowDto(now)(query.ReceiptRow{Status: "pending", RequestedAt: asked.Add(time.Second)}).Stalled)
	require.False(t, receiptRowDto(now)(query.ReceiptRow{Status: "received", RequestedAt: asked}).Stalled, "a settled receipt is never stalled")

	failed := receiptRowDto(now)(query.ReceiptRow{Status: "failed", RequestedAt: asked, FailedAt: now,
		Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}})
	require.False(t, failed.Stalled)
	require.Equal(t, &ReceiptFailureDto{Code: "invalid_batch", LineNo: 2, Field: "manufacturer_name", FieldCode: "required", FailedAt: now}, failed.Failure)

	note := debitNoteRowDto(now)(query.DebitNoteRow{Status: "failed", FailedAt: now, Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: "b1"}})
	require.Equal(t, &DebitNoteFailureDto{Code: "not_quarantined", BatchID: "b1", FailedAt: now}, note.Failure)
	require.True(t, debitNoteRowDto(now)(query.DebitNoteRow{Status: "pending", RequestedAt: asked}).Stalled)
}

// ADR 0074 for the fill of an opening bill's number (lane OA round 1): a caller who may fill
// (purchase.suppliers.import) but not read the opening payable (purchase.payments.read) gets 204, and the
// number is filled. The 200 with the GET's body is proven through the real mux (cmd/api).
func TestFillOpeningPayable_AWriterWhoMayNotReadGets204(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	tid := uuid.NewString()
	openings := openingpayabletest.NewFakeRepository()
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(uuid.NewString()), TenantID: tenancy.ID(tid), SupplierID: uuid.NewString(), Kind: openingpayable.KindBill,
		BillDate: now.AddDate(0, -2, 0), OpenPaise: 40000, ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := openings.AddMany(t.Context(), tenancy.ID(tid), []*openingpayable.OpeningPayable{o}); err != nil {
		t.Fatal(err)
	}
	s := server{log: slog.New(slog.NewTextHandler(io.Discard, nil)), a: app.Application{
		Commands: app.Commands{FillOpeningPayableNumber: command.NewFillOpeningPayableNumberHandler(inlineUoW{}, inlineUoW{}, openings, billtest.NewFakeRepository(), func() time.Time { return now })},
	}}
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Purchase.Suppliers.Import}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/", strings.NewReader(`{"bill_number":"SB-1"}`))
	req.SetPathValue("openingPayableId", o.ID().String())
	rec := httptest.NewRecorder()

	s.fillOpeningPayable(rec, req)

	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("%d %q, want 204 and no body", rec.Code, rec.Body.String())
	}
	if got := openings.Store[o.ID()]; got.Number() != "SB-1" {
		t.Fatalf("after the fill: %q, want SB-1", got.Number())
	}
}

// A statement row of either opening kind carries the old books' number, never a LeadKart one.
func TestLedgerRowDto_AnOpeningKeepsTheOldBooksNumber(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{query.PayableOpeningBill, query.LedgerOpeningOnAccount} {
		require.Equal(t, "OLD-7", ledgerRowDto(query.LedgerRow{Kind: kind, DocNumber: "OLD-7"}).Number, kind)
	}
}
