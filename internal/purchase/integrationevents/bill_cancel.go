// A cancelled bill (plan W1 Task 4): the receipts it covered take their billed quantities back by event.
package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// BillLineQty is the quantity one receipt line gives back.
type BillLineQty struct {
	LineNo int   `json:"line_no"`
	Qty    int64 `json:"qty"`
}

// BillReceiptRelease is what a cancelled bill had taken from one receipt.
type BillReceiptRelease struct {
	ReceiptID uuid.UUID     `json:"receipt_id"`
	Lines     []BillLineQty `json:"lines"`
}

// BillCancelledV1 — a bill nothing had settled was cancelled; it keeps its number and owes nothing. Wire alias `purchase.bill_cancelled.v1`. Tenant-scoped.
type BillCancelledV1 struct {
	BillID                uuid.UUID            `json:"bill_id"`
	SupplierID            uuid.UUID            `json:"supplier_id"`
	Number                string               `json:"number"`
	InvoiceNo             string               `json:"invoice_no"`
	Reason                string               `json:"reason"`
	Receipts              []BillReceiptRelease `json:"receipts"`
	CancelledByMembership uuid.UUID            `json:"cancelled_by_membership"`
	TenantIDClaim         uuid.UUID            `json:"tenant_id"`
	OccurredAtUTC         time.Time            `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillCancelledV1) Topic() string { return "purchase.bill_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e BillCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillCancelledV1{}
	_              = register(BillCancelledV1{})
)

// GoodsReceiptBillingReversedV1 — a receipt took back what a cancelled bill had billed of it. Wire alias `purchase.goods_receipt_billing_reversed.v1`. Tenant-scoped.
type GoodsReceiptBillingReversedV1 struct {
	ReceiptID     uuid.UUID `json:"receipt_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptBillingReversedV1) Topic() string {
	return "purchase.goods_receipt_billing_reversed.v1"
}

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptBillingReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptBillingReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptBillingReversedV1{}
	_              = register(GoodsReceiptBillingReversedV1{})
)

func billCancelled(e bill.Cancelled) (Event, error) {
	b, t, s, err := ids(e.BillID.String(), e.TenantID.String(), e.SupplierID)
	if err != nil {
		return nil, err
	}
	by, err := parseUUID("cancelled_by_membership", e.By.String())
	if err != nil {
		return nil, err
	}
	receipts := make([]BillReceiptRelease, 0, len(e.Receipts))
	for _, r := range e.Receipts {
		id, rerr := parseUUID("receipt_id", r.ReceiptID)
		if rerr != nil {
			return nil, rerr
		}
		lines := make([]BillLineQty, 0, len(r.Lines))
		for _, l := range r.Lines {
			lines = append(lines, BillLineQty{LineNo: l.LineNo, Qty: l.Qty})
		}
		receipts = append(receipts, BillReceiptRelease{ReceiptID: id, Lines: lines})
	}
	return BillCancelledV1{BillID: b, SupplierID: s, Number: docnumber.Format(docnumber.KindBill, e.NumberSeq), InvoiceNo: e.InvoiceNo,
		Reason: e.Reason, Receipts: receipts, CancelledByMembership: by, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

func receiptBillingReversed(e goodsreceipt.BillingReversed) (Event, error) {
	r, t, s, err := ids(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID)
	if err != nil {
		return nil, err
	}
	b, err := parseUUID("bill_id", e.BillID)
	if err != nil {
		return nil, err
	}
	return GoodsReceiptBillingReversedV1{ReceiptID: r, SupplierID: s, BillID: b, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}
