// Purchase's side of the goods-receipt cancellation saga (plan W1 Tasks 1-3): the packing material leaves,
// Inventory takes the batches' units back out, and the receipt is cancelled or received again.
package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// ReversedBatch is the units a cancellation takes back out of one batch.
type ReversedBatch struct {
	BatchID  uuid.UUID `json:"batch_id"`
	Quantity int64     `json:"quantity"`
	// CostPaise is what those units came in at in total.
	CostPaise int64 `json:"cost_paise,omitempty"`
}

// ReceiptMaterial is the quantity of one packing material a cancelled receipt had brought in.
type ReceiptMaterial struct {
	MaterialID uuid.UUID `json:"material_id"`
	Quantity   int64     `json:"quantity"`
}

// GoodsReceiptCancelStartedV1 — a cancellation waits for the receipt's packing material to leave. Wire alias `purchase.goods_receipt_cancel_started.v1`. Tenant-scoped.
type GoodsReceiptCancelStartedV1 struct {
	AttemptID             uuid.UUID         `json:"attempt_id"`
	ReceiptID             uuid.UUID         `json:"receipt_id"`
	Number                string            `json:"number"`
	Materials             []ReceiptMaterial `json:"materials"`
	RequestedByMembership uuid.UUID         `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID         `json:"tenant_id"`
	OccurredAtUTC         time.Time         `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptCancelStartedV1) Topic() string { return "purchase.goods_receipt_cancel_started.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptCancelStartedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptCancelStartedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptCancelStartedV1{}
	_              = register(GoodsReceiptCancelStartedV1{})
)

// ReceiptMaterialsWithdrawnV1 — the packing material of one cancel attempt left. Wire alias `purchase.receipt_materials_withdrawn.v1`. Tenant-scoped.
type ReceiptMaterialsWithdrawnV1 struct {
	AttemptID     uuid.UUID `json:"attempt_id"`
	ReceiptID     uuid.UUID `json:"receipt_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ReceiptMaterialsWithdrawnV1) Topic() string { return "purchase.receipt_materials_withdrawn.v1" }

// OccurredAt returns the domain timestamp.
func (e ReceiptMaterialsWithdrawnV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ReceiptMaterialsWithdrawnV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ReceiptMaterialsWithdrawnV1{}
	_              = register(ReceiptMaterialsWithdrawnV1{})
)

// ReceiptMaterialsWithdrawRefusedV1 — a material holds less than the receipt brought in, so nothing left. Wire alias `purchase.receipt_materials_withdraw_refused.v1`. Tenant-scoped.
type ReceiptMaterialsWithdrawRefusedV1 struct {
	AttemptID     uuid.UUID `json:"attempt_id"`
	ReceiptID     uuid.UUID `json:"receipt_id"`
	MaterialID    uuid.UUID `json:"material_id"`
	ShortQty      int64     `json:"short_qty"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ReceiptMaterialsWithdrawRefusedV1) Topic() string {
	return "purchase.receipt_materials_withdraw_refused.v1"
}

// OccurredAt returns the domain timestamp.
func (e ReceiptMaterialsWithdrawRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ReceiptMaterialsWithdrawRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ReceiptMaterialsWithdrawRefusedV1{}
	_              = register(ReceiptMaterialsWithdrawRefusedV1{})
)

// GoodsReceiptCancelRequestedV1 — Inventory is asked to take the receipt's units back out. RequestID is the cancel attempt. Wire alias `purchase.goods_receipt_cancel_requested.v1`. Tenant-scoped.
type GoodsReceiptCancelRequestedV1 struct {
	RequestID             uuid.UUID       `json:"request_id"`
	ReceiptID             uuid.UUID       `json:"receipt_id"`
	Number                string          `json:"number"`
	Batches               []ReversedBatch `json:"batches"`
	RequestedByMembership uuid.UUID       `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID       `json:"tenant_id"`
	OccurredAtUTC         time.Time       `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptCancelRequestedV1) Topic() string {
	return "purchase.goods_receipt_cancel_requested.v1"
}

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptCancelRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptCancelRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptCancelRequestedV1{}
	_              = register(GoodsReceiptCancelRequestedV1{})
)

// GoodsReceiptCancelledV1 — a goods receipt was cancelled; it keeps its number. Wire alias `purchase.goods_receipt_cancelled.v1`. Tenant-scoped.
type GoodsReceiptCancelledV1 struct {
	ReceiptID             uuid.UUID `json:"receipt_id"`
	PurchaseOrderID       uuid.UUID `json:"purchase_order_id,omitzero"`
	Number                string    `json:"number"`
	Reason                string    `json:"reason"`
	CancelledByMembership uuid.UUID `json:"cancelled_by_membership"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptCancelledV1) Topic() string { return "purchase.goods_receipt_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptCancelledV1{}
	_              = register(GoodsReceiptCancelledV1{})
)

// GoodsReceiptCancelFailedV1 — a cancellation was refused and the receipt is received again. RestoreMaterials says the material had left and must come back. Wire alias `purchase.goods_receipt_cancel_failed.v1`. Tenant-scoped.
type GoodsReceiptCancelFailedV1 struct {
	AttemptID        uuid.UUID         `json:"attempt_id"`
	ReceiptID        uuid.UUID         `json:"receipt_id"`
	Number           string            `json:"number"`
	Reason           string            `json:"reason"`
	BatchID          uuid.UUID         `json:"batch_id,omitzero"`
	BatchNumber      string            `json:"batch_number,omitzero"`
	ShortQty         int64             `json:"short_qty,omitzero"`
	RestoreMaterials bool              `json:"restore_materials"`
	Materials        []ReceiptMaterial `json:"materials"`
	TenantIDClaim    uuid.UUID         `json:"tenant_id"`
	OccurredAtUTC    time.Time         `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptCancelFailedV1) Topic() string { return "purchase.goods_receipt_cancel_failed.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptCancelFailedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptCancelFailedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptCancelFailedV1{}
	_              = register(GoodsReceiptCancelFailedV1{})
)

// fromReceiptCancel maps the facts of a cancellation (a receipt's, and a bill's release of its receipts); ok is
// false for any other event.
func fromReceiptCancel(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case goodsreceipt.CancelStarted:
		ev, err = receiptCancelStarted(e)
	case goodsreceipt.Abandoned:
		kind := AbandonedPurchaseReceipt
		if e.Cancel {
			kind = AbandonedPurchaseReversal
		}
		ev, err = stockRequestAbandoned(kind, e.RequestID, e.ReceiptID.String(), e.TenantID, e.RequestedBy.String(), e.At)
	case goodsreceipt.CancelRequested:
		ev, err = receiptCancelRequested(e)
	case goodsreceipt.Cancelled:
		ev, err = receiptCancelled(e)
	case goodsreceipt.CancelFailed:
		ev, err = receiptCancelFailed(e)
	case bill.Cancelled:
		ev, err = billCancelled(e)
	case goodsreceipt.BillingReversed:
		ev, err = receiptBillingReversed(e)
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// attemptIDs parses the receipt, the company, the cancel attempt and the member of one step.
func attemptIDs(receipt, company, attempt, member string) (r, t, a, m uuid.UUID, err error) {
	if r, t, a, err = ids(receipt, company, attempt); err != nil {
		return
	}
	m, err = parseUUID("requested_by_membership", member)
	return
}

func receiptMaterials(in []goodsreceipt.MaterialQty) ([]ReceiptMaterial, error) {
	out := make([]ReceiptMaterial, 0, len(in))
	for _, m := range in {
		id, err := parseUUID("material_id", m.MaterialID)
		if err != nil {
			return nil, err
		}
		out = append(out, ReceiptMaterial{MaterialID: id, Quantity: m.Quantity})
	}
	return out, nil
}

func receiptCancelStarted(e goodsreceipt.CancelStarted) (Event, error) {
	r, t, a, m, err := attemptIDs(e.ReceiptID.String(), e.TenantID.String(), e.AttemptID, e.RequestedBy.String())
	if err != nil {
		return nil, err
	}
	materials, err := receiptMaterials(e.Materials)
	if err != nil {
		return nil, err
	}
	return GoodsReceiptCancelStartedV1{AttemptID: a, ReceiptID: r, Number: docnumber.Format(docnumber.KindGoodsReceipt, e.NumberSeq),
		Materials: materials, RequestedByMembership: m, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

func receiptCancelRequested(e goodsreceipt.CancelRequested) (Event, error) {
	r, t, a, m, err := attemptIDs(e.ReceiptID.String(), e.TenantID.String(), e.AttemptID, e.RequestedBy.String())
	if err != nil {
		return nil, err
	}
	batches := make([]ReversedBatch, 0, len(e.Batches))
	for _, b := range e.Batches {
		id, berr := parseUUID("batch_id", b.BatchID)
		if berr != nil {
			return nil, berr
		}
		batches = append(batches, ReversedBatch{BatchID: id, Quantity: b.Quantity, CostPaise: b.CostPaise})
	}
	return GoodsReceiptCancelRequestedV1{RequestID: a, ReceiptID: r, Number: docnumber.Format(docnumber.KindGoodsReceipt, e.NumberSeq),
		Batches: batches, RequestedByMembership: m, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

func receiptCancelled(e goodsreceipt.Cancelled) (Event, error) {
	r, t, o, err := ids(e.ReceiptID.String(), e.TenantID.String(), e.PurchaseOrderID)
	if err != nil {
		return nil, err
	}
	by, err := parseUUID("cancelled_by_membership", e.CancelledBy.String())
	if err != nil {
		return nil, err
	}
	return GoodsReceiptCancelledV1{ReceiptID: r, PurchaseOrderID: o, Number: docnumber.Format(docnumber.KindGoodsReceipt, e.NumberSeq),
		Reason: e.Reason, CancelledByMembership: by, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

func receiptCancelFailed(e goodsreceipt.CancelFailed) (Event, error) {
	r, t, a, err := ids(e.ReceiptID.String(), e.TenantID.String(), e.AttemptID)
	if err != nil {
		return nil, err
	}
	materials, err := receiptMaterials(e.Materials)
	if err != nil {
		return nil, err
	}
	out := GoodsReceiptCancelFailedV1{AttemptID: a, ReceiptID: r, Number: docnumber.Format(docnumber.KindGoodsReceipt, e.NumberSeq), Reason: e.Code,
		BatchNumber: e.BatchNumber, ShortQty: e.ShortQty, RestoreMaterials: e.RestoreMaterials, Materials: materials,
		TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
	if e.BatchID != "" {
		if out.BatchID, err = parseUUID("batch_id", e.BatchID); err != nil {
			return nil, err
		}
	}
	return out, nil
}
