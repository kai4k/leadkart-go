package goodsreceipt

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// The cancellation of a received, unbilled receipt is a saga: the packing material leaves first, then
// Inventory takes the batches' units back out, and the receipt is cancelled. A refusal by either puts it back
// to received with the reason. Nothing is deleted: a cancelled receipt keeps its number and its lines.
const (
	// StatusCancelling is a receipt whose cancellation waits for a step to answer.
	StatusCancelling Status = "cancelling"
	// StatusCancelled is final: the stock and the packing material left, and no bill can take it.
	StatusCancelled Status = "cancelled"
)

// MaxCancelReasonChars bounds the reason a member gives for cancelling.
const MaxCancelReasonChars = 500

// CancelStep is the answer a cancelling receipt waits for.
type CancelStep string

// The two steps; they match the CHECK of purchase.goods_receipts.cancel_step.
const (
	CancelStepMaterials CancelStep = "materials"
	CancelStepStock     CancelStep = "stock"
)

// Refusals of the cancellation.
var (
	// ErrNotReceived — only a received receipt can be cancelled or billed (409).
	ErrNotReceived = errors.New("goodsreceipt: the receipt is not received")
	// ErrBilled — a bill has taken some of the receipt; cancel the bill first (409).
	ErrBilled = errors.New("goodsreceipt: the receipt is billed")
	// ErrAlreadyCancelled — the receipt is cancelled (409).
	ErrAlreadyCancelled = errors.New("goodsreceipt: the receipt is already cancelled")
	// ErrCancelInProgress — a cancellation is already under way (409).
	ErrCancelInProgress = errors.New("goodsreceipt: a cancellation is already in progress")
	// ErrNotCancelling — there is no cancellation to send again (409).
	ErrNotCancelling = errors.New("goodsreceipt: no cancellation is in progress")
)

// Cancellation is the latest attempt to cancel the receipt; the zero value when none was made. After a
// refused attempt the receipt is received again and the failure fields say why.
type Cancellation struct {
	Reason      string
	RequestedBy memberid.ID
	RequestedAt time.Time
	AttemptID   string
	Step        CancelStep
	// MaterialsOut is set once the packing material has left, so a later refusal puts it back.
	MaterialsOut       bool
	FailureCode        string
	FailureBatchID     string
	FailureBatchNumber string
	FailureShortQty    int64
	CancelledAt        time.Time
}

// ReversedBatch is what a cancellation takes back out of one Inventory batch.
type ReversedBatch struct {
	BatchID  string
	Quantity int64
	// CostPaise is the units' total landed cost: what Inventory costed them in at.
	CostPaise int64
}

// MaterialQty is a quantity of one packing material.
type MaterialQty struct {
	MaterialID string
	Quantity   int64
}

// OrderLineQty is what a cancelled receipt had taken in against one order line.
type OrderLineQty struct {
	POLineNo int
	Qty      int64
	Free     int64
}

// Cancellation returns the latest cancellation attempt.
func (g *GoodsReceipt) Cancellation() Cancellation { return g.cancel }

// ReversedBatches are the units the product lines brought in (accepted plus free), per batch, by batch id.
func (g *GoodsReceipt) ReversedBatches() []ReversedBatch {
	var out []ReversedBatch
	for _, id := range sumByKey(g.lines, LineProduct, func(l Line) string { return l.BatchID }) {
		var cost int64
		for _, l := range g.lines {
			if l.Kind == LineProduct && l.BatchID == id.key {
				cost += l.LandedRatePaise() * (l.ReceivedQty + l.FreeQty)
			}
		}
		out = append(out, ReversedBatch{BatchID: id.key, Quantity: id.qty, CostPaise: cost})
	}
	return out
}

// MaterialLines are the packing material the receipt brought in, per material, by material id.
func (g *GoodsReceipt) MaterialLines() []MaterialQty {
	var out []MaterialQty
	for _, m := range sumByKey(g.lines, LineMaterial, func(l Line) string { return l.ItemID }) {
		out = append(out, MaterialQty{MaterialID: m.key, Quantity: m.qty})
	}
	return out
}

type keyQty struct {
	key string
	qty int64
}

func sumByKey(lines []Line, kind LineKind, keyOf func(Line) string) []keyQty {
	var out []keyQty
	for _, l := range lines {
		key, qty := keyOf(l), l.ReceivedQty+l.FreeQty
		if l.Kind != kind || qty == 0 || key == "" {
			continue
		}
		i, found := slices.BinarySearchFunc(out, key, func(a keyQty, k string) int { return cmp.Compare(a.key, k) })
		if !found {
			out = slices.Insert(out, i, keyQty{key: key})
		}
		out[i].qty += qty
	}
	return out
}

// RequestCancel starts cancelling a received receipt of which no bill has taken anything. It clears the
// failure of an earlier attempt. A receipt that brought nothing in (every unit rejected) is cancelled at once.
func (g *GoodsReceipt) RequestCancel(reason string, by memberid.ID, attemptID string, now time.Time) error {
	switch g.status {
	case StatusReceived:
	case StatusCancelling:
		return ErrCancelInProgress
	case StatusCancelled:
		return ErrAlreadyCancelled
	case StatusPending, StatusFailed:
		return fmt.Errorf("%w: it is %s", ErrNotReceived, g.status)
	}
	for _, l := range g.lines {
		if l.BilledQty != 0 {
			return fmt.Errorf("%w: line %d", ErrBilled, l.LineNo)
		}
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, MaxCancelReasonChars, false)
	if err != nil {
		return err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", by.String()); err != nil {
		return err
	}
	if err := fieldcheck.UUID(ErrInvalid, "attempt_id", attemptID); err != nil {
		return err
	}
	g.cancel = Cancellation{Reason: reason, RequestedBy: by, RequestedAt: now.UTC(), AttemptID: attemptID}
	g.status = StatusCancelling
	g.version++
	switch {
	case len(g.MaterialLines()) > 0:
		g.cancel.Step = CancelStepMaterials
	case len(g.ReversedBatches()) > 0:
		g.cancel.Step = CancelStepStock
	default:
		g.cancelled(now)
		return nil
	}
	g.recordCancelStep(g.cancel.RequestedAt)
	return nil
}

// MaterialsWithdrawn takes the answer of the materials step of one attempt: the product lines go to Inventory
// next, or, without any, the receipt is cancelled. An answer for another attempt or step changes nothing
// (false, nil).
func (g *GoodsReceipt) MaterialsWithdrawn(attemptID string, now time.Time) (bool, error) {
	if !g.awaits(attemptID) || g.cancel.Step != CancelStepMaterials {
		return false, nil
	}
	g.cancel.MaterialsOut = true
	g.version++
	if len(g.ReversedBatches()) == 0 {
		g.cancelled(now)
		return true, nil
	}
	g.cancel.Step = CancelStepStock
	g.recordCancelStep(now.UTC())
	return true, nil
}

// ConfirmCancel takes Inventory's yes: the units left the batches, so the receipt is cancelled. An answer for
// another attempt or step changes nothing (false, nil).
func (g *GoodsReceipt) ConfirmCancel(attemptID string, now time.Time) (bool, error) {
	if !g.awaits(attemptID) || g.cancel.Step != CancelStepStock {
		return false, nil
	}
	g.version++
	g.cancelled(now)
	return true, nil
}

// FailCancel takes a refusal of either step: the receipt is received again, keeping why, and the event says
// whether the packing material had already left and must come back. An answer for another attempt changes
// nothing (false, nil).
func (g *GoodsReceipt) FailCancel(attemptID, code, batchID, batchNumber string, shortQty int64, now time.Time) (bool, error) {
	if !g.awaits(attemptID) {
		return false, nil
	}
	if code == "" {
		return false, fmt.Errorf("%w: a refused cancellation names its reason", ErrInvalid)
	}
	restore := g.cancel.MaterialsOut
	g.cancel.Step, g.cancel.MaterialsOut = "", false
	g.cancel.FailureCode, g.cancel.FailureBatchID = code, batchID
	g.cancel.FailureBatchNumber, g.cancel.FailureShortQty = batchNumber, shortQty
	g.status = StatusReceived
	g.version++
	g.recordEvent(CancelFailed{ReceiptID: g.id, TenantID: g.tenantID, NumberSeq: g.numberSeq, AttemptID: attemptID,
		Code: code, BatchID: batchID, BatchNumber: batchNumber, ShortQty: shortQty,
		RestoreMaterials: restore, Materials: g.MaterialLines(), At: now.UTC()})
	return true, nil
}

// Abandon gives up on the answer a pending receipt or a cancellation waits for. The request that is with
// Inventory is settled by Inventory's answer alone: it refuses it as abandoned if it has not decided it. A
// cancellation still at the materials step has asked Inventory nothing, so it ends here. Anything else is
// [ErrNotPending].
func (g *GoodsReceipt) Abandon(by memberid.ID, now time.Time) error {
	ev := Abandoned{ReceiptID: g.id, TenantID: g.tenantID, RequestID: g.id.String(), RequestedBy: by, At: now.UTC()}
	switch {
	case g.status == StatusPending:
	case g.status == StatusCancelling && g.cancel.Step == CancelStepStock:
		ev.RequestID, ev.Cancel = g.cancel.AttemptID, true
	case g.status == StatusCancelling:
		_, err := g.FailCancel(g.cancel.AttemptID, string(FailureAbandoned), "", "", 0, now)
		return err
	default:
		return fmt.Errorf("%w: it is %s", ErrNotPending, g.status)
	}
	g.version++
	g.recordEvent(ev)
	return nil
}

// ResendCancel sends the step in hand again under the same attempt, so the answering module replays its
// decision rather than acting twice.
func (g *GoodsReceipt) ResendCancel(now time.Time) error {
	if g.status != StatusCancelling {
		return fmt.Errorf("%w: it is %s", ErrNotCancelling, g.status)
	}
	g.cancel.RequestedAt = now.UTC()
	g.version++
	g.recordCancelStep(g.cancel.RequestedAt)
	return nil
}

func (g *GoodsReceipt) awaits(attemptID string) bool {
	return g.status == StatusCancelling && g.cancel.AttemptID == attemptID
}

func (g *GoodsReceipt) recordCancelStep(at time.Time) {
	if g.cancel.Step == CancelStepMaterials {
		g.recordEvent(CancelStarted{ReceiptID: g.id, TenantID: g.tenantID, NumberSeq: g.numberSeq, AttemptID: g.cancel.AttemptID,
			Materials: g.MaterialLines(), RequestedBy: g.cancel.RequestedBy, At: at})
		return
	}
	g.recordEvent(CancelRequested{ReceiptID: g.id, TenantID: g.tenantID, NumberSeq: g.numberSeq, AttemptID: g.cancel.AttemptID,
		Batches: g.ReversedBatches(), RequestedBy: g.cancel.RequestedBy, At: at})
}

func (g *GoodsReceipt) cancelled(now time.Time) {
	g.status, g.cancel.Step, g.cancel.CancelledAt = StatusCancelled, "", now.UTC()
	var lines []OrderLineQty
	for _, l := range g.lines {
		if l.POLineNo > 0 {
			lines = append(lines, OrderLineQty{POLineNo: l.POLineNo, Qty: l.ReceivedQty, Free: l.FreeQty})
		}
	}
	g.recordEvent(Cancelled{ReceiptID: g.id, TenantID: g.tenantID, NumberSeq: g.numberSeq, PurchaseOrderID: g.purchaseOrderID,
		Reason: g.cancel.Reason, OrderLines: lines, CancelledBy: g.cancel.RequestedBy, At: g.cancel.CancelledAt})
}
