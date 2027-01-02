package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// JobWorkLine is one material a person sends on a challan; the description, HSN and unit are stamped
// from the material master.
type JobWorkLine struct {
	MaterialID string
	QtySent    int64
	ValuePaise int64
}

// SendJobWorkCommand is the input of POST /purchase/job-work.
type SendJobWorkCommand struct {
	TenantID    tenancy.ID
	Actor       memberid.ID
	JobWorkerID string
	ChallanDate time.Time
	Purpose     string
	Lines       []JobWorkLine
}

// SendJobWorkResult carries the challan's id and its number.
type SendJobWorkResult struct {
	ChallanID jobwork.ID
	Number    string
}

// SendJobWorkHandler issues a challan: ONE tenant transaction. Each material leaves stock (materials
// locked in id order; the stock cannot go below zero), then the challan row.
type SendJobWorkHandler struct {
	uow       pg.TenantUnitOfWork
	lock      MaterialLocker
	challans  jobwork.Repository
	materials material.Repository
	suppliers supplier.Repository
	numbers   docnumber.Allocator
	seller    SellerReader
	now       func() time.Time
	newID     func() jobwork.ID
	newMoveID func() string
}

// NewSendJobWorkHandler wires the handler; both ID factories are required, now is required.
func NewSendJobWorkHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, challans jobwork.Repository, materials material.Repository, suppliers supplier.Repository, numbers docnumber.Allocator, seller SellerReader, now func() time.Time, newID func() jobwork.ID, newMoveID func() string) SendJobWorkHandler {
	if newID == nil || newMoveID == nil {
		panic("command: NewSendJobWorkHandler ID factories required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return SendJobWorkHandler{uow: uow, lock: lock, challans: challans, materials: materials, suppliers: suppliers, numbers: numbers, seller: seller, now: now, newID: newID, newMoveID: newMoveID}
}

// Handle issues the challan. Refusals: supplier.ErrNotFound / ErrSupplierInactive, material.ErrNotFound /
// ErrInactive / ErrInsufficientStock, jobwork.ErrInvalid.
func (h SendJobWorkHandler) Handle(ctx context.Context, cmd SendJobWorkCommand) (SendJobWorkResult, error) {
	if err := requireTenant("send job work", cmd.TenantID); err != nil {
		return SendJobWorkResult{}, err
	}
	seller, err := h.seller.Seller(ctx, cmd.TenantID, cmd.ChallanDate)
	if err != nil {
		return SendJobWorkResult{}, fmt.Errorf("send job work: %w", err)
	}
	var out SendJobWorkResult
	err = h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		// the company's packing-material lock first ([MaterialLocker])
		if err := h.lock.LockMaterials(ctx, cmd.TenantID); err != nil {
			return err
		}
		worker, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.JobWorkerID)
		if err != nil {
			return err
		}
		// ITC-04 reports the job worker's state: an imported supplier without one is the gap
		if err := worker.RequireStateToPurchase(); err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindJobWork)
		if err != nil {
			return fmt.Errorf("send job work: %w", err)
		}
		number := docnumber.Format(docnumber.KindJobWork, seq)
		lines, err := h.issue(ctx, cmd, number)
		if err != nil {
			return err
		}
		c, err := jobwork.New(jobwork.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor, JobWorkerID: cmd.JobWorkerID,
			ChallanDate: cmd.ChallanDate, Purpose: cmd.Purpose, Lines: lines,
			Parties: company.Parties{Seller: seller, Supplier: supplierParty(worker.Details())}, Now: h.now()})
		if err != nil {
			return err
		}
		if err := h.challans.Add(ctx, c); err != nil {
			return err
		}
		out = SendJobWorkResult{ChallanID: c.ID(), Number: number}
		return nil
	})
	return out, err
}

// issue takes each material out of stock (in id order) and returns the challan's lines.
func (h SendJobWorkHandler) issue(ctx context.Context, cmd SendJobWorkCommand, number string) ([]jobwork.LineInput, error) {
	out := make([]jobwork.LineInput, len(cmd.Lines))
	order := make([]int, len(cmd.Lines))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return compareStrings(cmd.Lines[a].MaterialID, cmd.Lines[b].MaterialID) })
	for _, i := range order {
		l := cmd.Lines[i]
		var facts material.Details
		err := h.materials.UpdateByID(ctx, cmd.TenantID, material.ID(l.MaterialID), func(m *material.Material) (bool, error) {
			facts = m.Details()
			if l.QtySent <= 0 {
				return false, fmt.Errorf("%w: line %d: qty_sent must be > 0", jobwork.ErrInvalid, i+1)
			}
			merr := m.Apply(material.MovementJobWorkOut, -l.QtySent, number, cmd.Actor, h.newMoveID(), h.now())
			return merr == nil, merr
		})
		if err != nil {
			return nil, err
		}
		// the GST rate and the type of goods (packing material is an input) are stamped for ITC-04 table 4
		out[i] = jobwork.LineInput{MaterialID: l.MaterialID, Description: facts.Name, HSN: facts.HSN, UQC: strings.ToUpper(facts.Unit),
			GSTRateBps: facts.GSTRateBps, GoodsType: jobwork.GoodsInputs, QtySent: l.QtySent, ValuePaise: l.ValuePaise}
	}
	return out, nil
}

// ----- receive back -----------------------------------------------------------

// ReceiveJobWorkCommand is the input of POST /job-work/{id}/receipts.
type ReceiveJobWorkCommand struct {
	TenantID   tenancy.ID
	Actor      memberid.ID
	ChallanID  jobwork.ID
	ReceivedOn time.Time
	ChallanRef string
	// ChallanDate is the job worker's challan date (zero takes ReceivedOn); NatureOfJobWork what it did.
	ChallanDate     time.Time
	NatureOfJobWork string
	Lines           []jobwork.ReceiptLine
	FGDescription   string
	FGQty           int64
	// GRNID is the goods receipt that took the finished goods in, if any: one of the job worker's.
	GRNID string
}

// ErrReceiptNotOfJobWorker — the goods receipt named on a job-work receipt is not the job worker's (422 receipt_mismatch).
var ErrReceiptNotOfJobWorker = errors.New("purchase: the goods receipt is not the job worker's")

// ReceiveJobWorkResult is empty: the answer is the resource, read by the caller (ADR 0074).
type ReceiveJobWorkResult struct{}

// ReceiveJobWorkHandler books a receipt against a challan: ONE tenant transaction. The challan's
// balance moves under its row lock; returned material goes back into stock (materials in id order).
type ReceiveJobWorkHandler struct {
	uow       pg.TenantUnitOfWork
	lock      MaterialLocker
	challans  jobwork.Repository
	materials material.Repository
	receipts  goodsreceipt.Repository
	now       func() time.Time
	newMoveID func() string
}

// NewReceiveJobWorkHandler wires the handler; newMoveID is required, now is required.
func NewReceiveJobWorkHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, challans jobwork.Repository, materials material.Repository, receipts goodsreceipt.Repository, now func() time.Time, newMoveID func() string) ReceiveJobWorkHandler {
	if newMoveID == nil {
		panic("command: NewReceiveJobWorkHandler newMoveID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return ReceiveJobWorkHandler{uow: uow, lock: lock, challans: challans, materials: materials, receipts: receipts, now: now, newMoveID: newMoveID}
}

// checkReceipt refuses a goods receipt link that does not exist or is not the job worker's (PUR-M10).
func (h ReceiveJobWorkHandler) checkReceipt(ctx context.Context, tenantID tenancy.ID, grnID, jobWorkerID string) error {
	if grnID == "" {
		return nil
	}
	g, err := h.receipts.GetByID(ctx, tenantID, goodsreceipt.ID(grnID))
	if errors.Is(err, goodsreceipt.ErrNotFound) {
		return ErrReceiptNotOfJobWorker
	}
	if err != nil {
		return fmt.Errorf("receive job work: %w", err)
	}
	if g.SupplierID() != jobWorkerID {
		return ErrReceiptNotOfJobWorker
	}
	return nil
}

// Handle books the receipt. Refusals: jobwork.ErrNotFound / ErrClosed / ErrOverReceived / ErrInvalid,
// ErrReceiptNotOfJobWorker.
func (h ReceiveJobWorkHandler) Handle(ctx context.Context, cmd ReceiveJobWorkCommand) (ReceiveJobWorkResult, error) {
	if err := requireTenant("receive job work", cmd.TenantID); err != nil {
		return ReceiveJobWorkResult{}, err
	}
	now := h.now()
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		// returned material goes back into stock: the company's packing-material lock first ([MaterialLocker])
		if slices.ContainsFunc(cmd.Lines, func(l jobwork.ReceiptLine) bool { return l.QtyReturned > 0 }) {
			if err := h.lock.LockMaterials(ctx, cmd.TenantID); err != nil {
				return err
			}
		}
		back := map[string]int64{} // material id → returned quantity
		var number int64
		err := h.challans.UpdateByID(ctx, cmd.TenantID, cmd.ChallanID, func(c *jobwork.Challan) (bool, error) {
			if err := h.checkReceipt(ctx, cmd.TenantID, cmd.GRNID, c.JobWorkerID()); err != nil {
				return false, err
			}
			if err := c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: cmd.ReceivedOn, ChallanRef: cmd.ChallanRef, ChallanDate: cmd.ChallanDate,
				NatureOfJobWork: cmd.NatureOfJobWork, Lines: cmd.Lines, FGDescription: cmd.FGDescription, FGQty: cmd.FGQty, GRNID: cmd.GRNID}, now); err != nil {
				return false, err
			}
			number = c.NumberSeq()
			lines := c.Lines()
			for _, r := range cmd.Lines {
				back[lines[r.LineNo-1].MaterialID] += r.QtyReturned
			}
			return true, nil
		})
		if err != nil {
			return err
		}
		return h.restock(ctx, cmd, back, docnumber.Format(docnumber.KindJobWork, number))
	})
	return ReceiveJobWorkResult{}, err
}

func (h ReceiveJobWorkHandler) restock(ctx context.Context, cmd ReceiveJobWorkCommand, back map[string]int64, ref string) error {
	return moveMaterialQuantities(ctx, h.materials, cmd.TenantID, back, func(m *material.Material, qty int64) error {
		return m.Apply(material.MovementJobWorkIn, qty, ref, cmd.Actor, h.newMoveID(), h.now())
	})
}

// moveMaterialQuantities applies move to each material with a positive quantity, in id order.
func moveMaterialQuantities(ctx context.Context, materials material.Repository, tenantID tenancy.ID, qty map[string]int64, move func(*material.Material, int64) error) error {
	for _, id := range slices.Sorted(maps.Keys(qty)) {
		if qty[id] == 0 {
			continue
		}
		err := materials.UpdateByID(ctx, tenantID, material.ID(id), func(m *material.Material) (bool, error) {
			err := move(m, qty[id])
			return err == nil, err
		})
		if err != nil {
			return err
		}
	}
	return nil
}
