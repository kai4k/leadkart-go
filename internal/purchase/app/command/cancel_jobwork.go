package command

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// CancelJobWorkCommand is the input of POST /purchase/job-work-challans/{challanId}/cancellations.
type CancelJobWorkCommand struct {
	TenantID  tenancy.ID
	Actor     memberid.ID
	ChallanID jobwork.ID
	Reason    string
}

// CancelJobWorkHandler cancels a challan and puts what it sent back into stock, in ONE tenant transaction.
type CancelJobWorkHandler struct{ d jobWorkCancel }

// NewCancelJobWorkHandler wires the handler; all dependencies are required.
func NewCancelJobWorkHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, challans jobwork.Repository, materials material.Repository, now func() time.Time, newMoveID func() string) CancelJobWorkHandler {
	return CancelJobWorkHandler{newJobWorkCancel(uow, lock, challans, materials, now, newMoveID)}
}

// Handle cancels the challan. Refusals: jobwork.ErrNotFound / ErrCancelled / ErrHasReceipts / ErrInvalid.
func (h CancelJobWorkHandler) Handle(ctx context.Context, cmd CancelJobWorkCommand) error {
	if err := requireTenant("cancel job work", cmd.TenantID); err != nil {
		return err
	}
	return h.d.run(ctx, cmd.TenantID, cmd.ChallanID, func(c *jobwork.Challan, qty map[string]int64) error {
		for _, l := range c.Lines() {
			qty[l.MaterialID] += l.QtySent
		}
		return c.Cancel(cmd.Reason, cmd.Actor, h.d.now())
	}, func(m *material.Material, qty int64, ref string) error {
		return m.UndoJobWorkOut(qty, ref, cmd.Actor, h.d.newMoveID(), h.d.now())
	})
}

// CancelJobWorkReceiptCommand is the input of POST /purchase/job-work-challans/{challanId}/receipts/{receiptNo}/cancellations.
type CancelJobWorkReceiptCommand struct {
	TenantID  tenancy.ID
	Actor     memberid.ID
	ChallanID jobwork.ID
	ReceiptNo int
	Reason    string
}

// CancelJobWorkReceiptHandler cancels a receipt and takes the material it returned back out of stock, in
// ONE tenant transaction.
type CancelJobWorkReceiptHandler struct{ d jobWorkCancel }

// NewCancelJobWorkReceiptHandler wires the handler; all dependencies are required.
func NewCancelJobWorkReceiptHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, challans jobwork.Repository, materials material.Repository, now func() time.Time, newMoveID func() string) CancelJobWorkReceiptHandler {
	return CancelJobWorkReceiptHandler{newJobWorkCancel(uow, lock, challans, materials, now, newMoveID)}
}

// Handle cancels the receipt. Refusals: jobwork.ErrNotFound / ErrReceiptNotFound / ErrReceiptCancelled /
// ErrInvalid, material.ErrInsufficientStock (the returned material has been used since).
func (h CancelJobWorkReceiptHandler) Handle(ctx context.Context, cmd CancelJobWorkReceiptCommand) error {
	if err := requireTenant("cancel job work receipt", cmd.TenantID); err != nil {
		return err
	}
	return h.d.run(ctx, cmd.TenantID, cmd.ChallanID, func(c *jobwork.Challan, qty map[string]int64) error {
		if err := c.CancelReceipt(cmd.ReceiptNo, cmd.Reason, cmd.Actor, h.d.now()); err != nil {
			return err
		}
		lines := c.Lines()
		for _, r := range c.Receipts()[cmd.ReceiptNo-1].Lines {
			qty[lines[r.LineNo-1].MaterialID] += r.QtyReturned
		}
		return nil
	}, func(m *material.Material, qty int64, ref string) error {
		return m.UndoJobWorkIn(qty, ref, cmd.Actor, h.d.newMoveID(), h.d.now())
	})
}

// jobWorkCancel is what both cancellations share.
type jobWorkCancel struct {
	uow       pg.TenantUnitOfWork
	lock      MaterialLocker
	challans  jobwork.Repository
	materials material.Repository
	now       func() time.Time
	newMoveID func() string
}

func newJobWorkCancel(uow pg.TenantUnitOfWork, lock MaterialLocker, challans jobwork.Repository, materials material.Repository, now func() time.Time, newMoveID func() string) jobWorkCancel {
	if now == nil || newMoveID == nil {
		panic("command: job-work cancel requires now and newMoveID")
	}
	return jobWorkCancel{uow: uow, lock: lock, challans: challans, materials: materials, now: now, newMoveID: newMoveID}
}

// run takes the material lock first ([MaterialLocker]), changes the challan under its row lock and then
// moves the materials change names.
func (d jobWorkCancel) run(ctx context.Context, tenantID tenancy.ID, id jobwork.ID,
	change func(*jobwork.Challan, map[string]int64) error, move func(*material.Material, int64, string) error,
) error {
	return d.uow.WithinTenantTx(ctx, tenantID, func(ctx context.Context) error {
		if err := d.lock.LockMaterials(ctx, tenantID); err != nil {
			return err
		}
		qty := map[string]int64{}
		var ref string
		err := d.challans.UpdateByID(ctx, tenantID, id, func(c *jobwork.Challan) (bool, error) {
			ref = docnumber.Format(docnumber.KindJobWork, c.NumberSeq())
			err := change(c, qty)
			return err == nil, err
		})
		if err != nil {
			return err
		}
		return moveMaterialQuantities(ctx, d.materials, tenantID, qty, func(m *material.Material, n int64) error { return move(m, n, ref) })
	})
}
