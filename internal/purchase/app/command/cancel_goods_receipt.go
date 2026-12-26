package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// The cancellation of a received receipt (design X4E). Every step is one tenant transaction guarded by the
// receipt's attempt and step, so a redelivered or resent message changes nothing. Packing material and the
// purchase order are Purchase's own, so they move in the same transaction as the receipt; the product batches
// are Inventory's, asked by event. Lock order: materials, receipt, order, material rows.

// MaterialUsedError refuses a cancellation whose packing material is no longer all on hand (409 material_used).
// Line is the index of the receipt's first line of that material.
type MaterialUsedError struct{ Line int }

func (e *MaterialUsedError) Error() string {
	return fmt.Sprintf("purchase: lines[%d]: the packing material has been used", e.Line)
}

// ReceiptCancelDeps are what the steps of a cancellation share.
type ReceiptCancelDeps struct {
	UoW       pg.TenantUnitOfWork
	Lock      MaterialLocker
	Receipts  goodsreceipt.Repository
	Orders    purchaseorder.Repository
	Materials material.Repository
	Now       func() time.Time
	// NewID mints attempt and material movement ids.
	NewID func() string
}

func (d ReceiptCancelDeps) mustBeWired() ReceiptCancelDeps {
	if d.UoW == nil || d.Lock == nil || d.Receipts == nil || d.Orders == nil || d.Materials == nil || d.Now == nil || d.NewID == nil {
		panic("command: a receipt cancellation requires every dependency")
	}
	return d
}

// step runs one step: under the material lock when the receipt has material lines (they never change, so the
// unlocked read only chooses the lock), fn changes the receipt; a receipt it leaves cancelled gives its
// quantities back to the purchase order.
func (d ReceiptCancelDeps) step(ctx context.Context, tid tenancy.ID, id goodsreceipt.ID, fn func(context.Context, *goodsreceipt.GoodsReceipt, time.Time) (bool, error)) error {
	return d.UoW.WithinTenantTx(ctx, tid, func(ctx context.Context) error {
		seen, err := d.Receipts.GetByID(ctx, tid, id)
		if err != nil {
			return err
		}
		if len(seen.MaterialLines()) > 0 {
			if err := d.Lock.LockMaterials(ctx, tid); err != nil {
				return err
			}
		}
		now := d.Now().UTC()
		return d.Receipts.UpdateByID(ctx, tid, id, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
			changed, err := fn(ctx, g, now)
			if err != nil || !changed || g.Status() != goodsreceipt.StatusCancelled {
				return changed, err
			}
			return true, reverseOrderReceipt(ctx, d.Orders, g, now)
		})
	})
}

// shortMaterial names the first material of the receipt that holds less than the receipt brought in.
func (d ReceiptCancelDeps) shortMaterial(ctx context.Context, g *goodsreceipt.GoodsReceipt) (id string, short int64, err error) {
	for _, q := range g.MaterialLines() {
		m, err := d.Materials.GetByID(ctx, g.TenantID(), material.ID(q.MaterialID))
		if err != nil {
			return "", 0, err
		}
		if m.OnHand() < q.Quantity {
			return q.MaterialID, q.Quantity - m.OnHand(), nil
		}
	}
	return "", 0, nil
}

// moveReceiptMaterials takes the receipt's packing material out of the ledger, or puts it back.
func (d ReceiptCancelDeps) moveReceiptMaterials(ctx context.Context, g *goodsreceipt.GoodsReceipt, lines []goodsreceipt.MaterialQty, actor memberid.ID, now time.Time,
	move func(*material.Material, int64, string, memberid.ID, string, time.Time) error,
) error {
	number := docnumber.Format(docnumber.KindGoodsReceipt, g.NumberSeq())
	for _, q := range lines {
		err := d.Materials.UpdateByID(ctx, g.TenantID(), material.ID(q.MaterialID), func(m *material.Material) (bool, error) {
			err := move(m, q.Quantity, number, actor, d.NewID(), now)
			return err == nil, err
		})
		if err != nil {
			return fmt.Errorf("material %s: %w", q.MaterialID, err)
		}
	}
	return nil
}

// ----- start -------------------------------------------------------------------------

// ErrReceiptDebited refuses to cancel a receipt a live debit note returns goods of (409 receipt_has_debit_note).
var ErrReceiptDebited = errors.New("purchase: a debit note returns goods of this receipt")

// CancelGoodsReceiptCommand asks to cancel a received receipt no bill or debit note has taken from.
type CancelGoodsReceiptCommand struct {
	TenantID tenancy.ID
	Receipt  goodsreceipt.ID
	Reason   string
	Actor    memberid.ID
}

// CancelGoodsReceiptHandler starts the cancellation. A receipt that brought nothing in is cancelled at once.
type CancelGoodsReceiptHandler struct {
	d     ReceiptCancelDeps
	money MoneyLocker
	notes debitnote.Repository
}

// NewCancelGoodsReceiptHandler wires the handler; every dependency is required.
func NewCancelGoodsReceiptHandler(d ReceiptCancelDeps, money MoneyLocker, notes debitnote.Repository) CancelGoodsReceiptHandler {
	if money == nil || notes == nil {
		panic("command: NewCancelGoodsReceiptHandler requires every dependency")
	}
	return CancelGoodsReceiptHandler{d: d.mustBeWired(), money: money, notes: notes}
}

// Handle starts the cancellation, or refuses it.
func (h CancelGoodsReceiptHandler) Handle(ctx context.Context, cmd CancelGoodsReceiptCommand) error {
	if err := requireTenant("cancel goods receipt", cmd.TenantID); err != nil {
		return err
	}
	// whose money lock to take, read before the transaction: a receipt never changes supplier
	seen, err := h.d.Receipts.GetByID(ctx, cmd.TenantID, cmd.Receipt)
	if err != nil {
		return fmt.Errorf("purchase cancel goods receipt: %w", err)
	}
	err = h.d.UoW.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		// debit notes are issued under this lock, so none can name the receipt while it is cancelled
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.SupplierID()); err != nil {
			return err
		}
		return h.cancel(ctx, cmd, seen.SupplierID())
	})
	if err != nil {
		return fmt.Errorf("purchase cancel goods receipt: %w", err)
	}
	return nil
}

func (h CancelGoodsReceiptHandler) cancel(ctx context.Context, cmd CancelGoodsReceiptCommand, supplierID string) error {
	notes, err := h.notes.ListLiveOfSupplier(ctx, cmd.TenantID, supplierID)
	if err != nil {
		return err
	}
	if debitnote.NamesReceipt(notes, cmd.Receipt.String()) {
		return ErrReceiptDebited
	}
	return h.d.step(ctx, cmd.TenantID, cmd.Receipt, func(ctx context.Context, g *goodsreceipt.GoodsReceipt, now time.Time) (bool, error) {
		if err := g.RequestCancel(cmd.Reason, cmd.Actor, h.d.NewID(), now); err != nil {
			return false, err
		}
		// used material is refused here, while a person is asking; the step checks again when it takes it
		id, _, err := h.d.shortMaterial(ctx, g)
		if err != nil || id == "" {
			return err == nil, err
		}
		for i, l := range g.Lines() {
			if l.Kind == goodsreceipt.LineMaterial && l.ItemID == id {
				return false, &MaterialUsedError{Line: i}
			}
		}
		return false, &MaterialUsedError{}
	})
}

// ----- packing material --------------------------------------------------------------

// ReceiptCancelStepCommand names the attempt a step or an answer belongs to.
type ReceiptCancelStepCommand struct {
	TenantID  tenancy.ID
	ReceiptID goodsreceipt.ID
	AttemptID string
}

// WithdrawReceiptMaterialsHandler takes the packing material out, all of it or none: a material that was used
// meanwhile refuses the attempt.
type WithdrawReceiptMaterialsHandler struct{ d ReceiptCancelDeps }

// NewWithdrawReceiptMaterialsHandler wires the handler; every dependency is required.
func NewWithdrawReceiptMaterialsHandler(d ReceiptCancelDeps) WithdrawReceiptMaterialsHandler {
	return WithdrawReceiptMaterialsHandler{d: d.mustBeWired()}
}

// Handle withdraws the material of the attempt.
func (h WithdrawReceiptMaterialsHandler) Handle(ctx context.Context, cmd ReceiptCancelStepCommand) error {
	err := h.d.step(ctx, cmd.TenantID, cmd.ReceiptID, func(ctx context.Context, g *goodsreceipt.GoodsReceipt, now time.Time) (bool, error) {
		c := g.Cancellation()
		if g.Status() != goodsreceipt.StatusCancelling || c.AttemptID != cmd.AttemptID || c.Step != goodsreceipt.CancelStepMaterials {
			return false, nil
		}
		id, short, err := h.d.shortMaterial(ctx, g)
		if err != nil {
			return false, err
		}
		if id != "" {
			return g.FailCancel(cmd.AttemptID, "material_used", "", "", short, now)
		}
		if err := h.d.moveReceiptMaterials(ctx, g, g.MaterialLines(), c.RequestedBy, now, (*material.Material).ReverseReceipt); err != nil {
			return false, err
		}
		return g.MaterialsWithdrawn(cmd.AttemptID, now)
	})
	if err != nil {
		return fmt.Errorf("purchase withdraw receipt materials: %w", err)
	}
	return nil
}

// ----- Inventory's answers -----------------------------------------------------------

// ConfirmReceiptCancelHandler takes Inventory's yes: the units left the batches.
type ConfirmReceiptCancelHandler struct{ d ReceiptCancelDeps }

// NewConfirmReceiptCancelHandler wires the handler; every dependency is required.
func NewConfirmReceiptCancelHandler(d ReceiptCancelDeps) ConfirmReceiptCancelHandler {
	return ConfirmReceiptCancelHandler{d: d.mustBeWired()}
}

// Handle cancels the receipt.
func (h ConfirmReceiptCancelHandler) Handle(ctx context.Context, cmd ReceiptCancelStepCommand) error {
	err := h.d.step(ctx, cmd.TenantID, cmd.ReceiptID, func(_ context.Context, g *goodsreceipt.GoodsReceipt, now time.Time) (bool, error) {
		return g.ConfirmCancel(cmd.AttemptID, now)
	})
	if err != nil {
		return fmt.Errorf("purchase confirm receipt cancel: %w", err)
	}
	return nil
}

// RefuseReceiptCancelCommand is Inventory's no.
type RefuseReceiptCancelCommand struct {
	ReceiptCancelStepCommand
	Reason      string
	BatchID     string
	BatchNumber string
	ShortQty    int64
}

// RefuseReceiptCancelHandler makes the receipt received again, with the reason, and puts back the packing
// material that had left.
type RefuseReceiptCancelHandler struct{ d ReceiptCancelDeps }

// NewRefuseReceiptCancelHandler wires the handler; every dependency is required.
func NewRefuseReceiptCancelHandler(d ReceiptCancelDeps) RefuseReceiptCancelHandler {
	return RefuseReceiptCancelHandler{d: d.mustBeWired()}
}

// Handle refuses the attempt.
func (h RefuseReceiptCancelHandler) Handle(ctx context.Context, cmd RefuseReceiptCancelCommand) error {
	err := h.d.step(ctx, cmd.TenantID, cmd.ReceiptID, func(ctx context.Context, g *goodsreceipt.GoodsReceipt, now time.Time) (bool, error) {
		c := g.Cancellation() // FailCancel clears MaterialsOut
		changed, err := g.FailCancel(cmd.AttemptID, cmd.Reason, cmd.BatchID, cmd.BatchNumber, cmd.ShortQty, now)
		if err != nil || !changed || !c.MaterialsOut {
			return changed, err
		}
		return true, h.d.moveReceiptMaterials(ctx, g, g.MaterialLines(), c.RequestedBy, now, (*material.Material).UndoReceiptReversal)
	})
	if err != nil {
		return fmt.Errorf("purchase refuse receipt cancel: %w", err)
	}
	return nil
}

// ----- resend ------------------------------------------------------------------------

// ResendReceiptCancelCommand is "Try again" of a cancellation whose step is late.
type ResendReceiptCancelCommand struct {
	TenantID tenancy.ID
	Receipt  goodsreceipt.ID
}

// ResendReceiptCancelHandler sends the step in hand again under the same attempt. A receipt that is not
// cancelling is [goodsreceipt.ErrNotCancelling].
type ResendReceiptCancelHandler struct {
	receipts goodsreceipt.Repository
	now      func() time.Time
}

// NewResendReceiptCancelHandler wires the handler; every dependency is required.
func NewResendReceiptCancelHandler(receipts goodsreceipt.Repository, now func() time.Time) ResendReceiptCancelHandler {
	if receipts == nil || now == nil {
		panic("command: NewResendReceiptCancelHandler requires every dependency")
	}
	return ResendReceiptCancelHandler{receipts: receipts, now: now}
}

// Handle re-sends the step.
func (h ResendReceiptCancelHandler) Handle(ctx context.Context, cmd ResendReceiptCancelCommand) error {
	if err := requireTenant("resend receipt cancel", cmd.TenantID); err != nil {
		return err
	}
	return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.Receipt, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
		err := g.ResendCancel(h.now().UTC())
		return err == nil, err
	})
}
