package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// Refusals of a debit note's lines.
var (
	// ErrBatchNotOfSupplier — the batch to send back did not come in from this supplier (422 batch_not_from_supplier).
	ErrBatchNotOfSupplier = errors.New("purchase: the batch did not come in from this supplier")
	// ErrBillLineRequired — a short or rate-difference line names a line of the note's bill (422 bill_line_required).
	ErrBillLineRequired = errors.New("purchase: a short or rate-difference note names a line of its bill")
)

// DebitNoteLine is what a person states of one line of a debit note; the handler stamps the rest.
//
//   - An expired or damaged line names the batch going back (and may name its product, which must be the
//     batch's). Its rate, HSN and GST come from the receipt line the batch came in on from this supplier
//     (the bill's rate when the note names a bill that billed that receipt line).
//   - A short or rate-difference line names a line of the note's bill (BillLineNo). A short line debits
//     the bill line's rate; a rate-difference line states the difference per unit (RatePaise), at most
//     the billed rate.
type DebitNoteLine struct {
	BatchID     string
	ProductID   string
	BillLineNo  int
	Description string
	Qty         int64
	RatePaise   int64
}

// IssueDebitNoteCommand is the input of POST /purchase/debit-notes.
type IssueDebitNoteCommand struct {
	TenantID   tenancy.ID
	Actor      memberid.ID
	SupplierID string
	// BillID is the bill whose outstanding amount the note lowers; empty for none (a goods return only).
	BillID string
	Reason debitnote.Reason
	Lines  []DebitNoteLine
}

// IssueDebitNoteResult carries the note's id, its number and its status: pending for a goods return (Inventory has
// yet to send the units back), issued for the other reasons.
type IssueDebitNoteResult struct {
	NoteID debitnote.ID
	Number string
	Status debitnote.Status
}

// IssueDebitNoteHandler issues a debit note: ONE tenant transaction under the supplier's money lock
// ([creditSettlement]: the note lowers a bill's outstanding or holds its amount as credit, both the supplier's
// money). Every line is stamped by the server (rate, HSN, GST and the tax heads through common/gsttax); the note's
// value with GST comes off the bill's outstanding amount under the bill's lock (the semantic lock of a pending note).
// A goods return is saved Pending, its units checked against the quarantine first (a read before the transaction),
// and its recorded event asks Inventory to send them back; the other reasons are issued at once.
type IssueDebitNoteHandler struct {
	uow        pg.TenantUnitOfWork
	money      MoneyLocker
	notes      debitnote.Repository
	bills      bill.Repository
	receipts   goodsreceipt.Repository
	suppliers  supplier.Repository
	company    CompanyStateResolver
	quarantine QuarantineReader
	numbers    docnumber.Allocator
	now        func() time.Time
	newID      func() debitnote.ID
}

// NewIssueDebitNoteHandler wires the handler; newID is required, now is required.
func NewIssueDebitNoteHandler(uow pg.TenantUnitOfWork, money MoneyLocker, notes debitnote.Repository, bills bill.Repository, receipts goodsreceipt.Repository, suppliers supplier.Repository, company CompanyStateResolver, quarantine QuarantineReader, numbers docnumber.Allocator, now func() time.Time, newID func() debitnote.ID) IssueDebitNoteHandler {
	if newID == nil {
		panic("command: NewIssueDebitNoteHandler newID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return IssueDebitNoteHandler{uow: uow, money: money, notes: notes, bills: bills, receipts: receipts, suppliers: suppliers, company: company,
		quarantine: quarantine, numbers: numbers, now: now, newID: newID}
}

// Handle issues the note. Refusals: supplier.ErrNotFound, a company without a GSTIN (*completeness.MissingError), debitnote.ErrInvalid,
// bill.ErrNotFound, ErrBillNotOfSupplier, ErrBillLineRequired, ErrBatchNotOfSupplier, ErrItemMismatch,
// bill.ErrExceedsOutstanding, ErrBatchNotFound, ErrNotQuarantined.
func (h IssueDebitNoteHandler) Handle(ctx context.Context, cmd IssueDebitNoteCommand) (IssueDebitNoteResult, error) {
	if err := requireTenant("issue debit note", cmd.TenantID); err != nil {
		return IssueDebitNoteResult{}, err
	}
	// the company's state comes from Identity on a connection of its own: read before the transaction
	companyState, err := companyStateOf(ctx, h.company, cmd.TenantID)
	if err != nil {
		return IssueDebitNoteResult{}, err
	}
	sources, err := h.checkReturn(ctx, cmd)
	if err != nil {
		return IssueDebitNoteResult{}, err
	}
	var out IssueDebitNoteResult
	err = h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.SupplierID); err != nil {
			return err
		}
		sup, err := h.suppliers.GetByID(ctx, cmd.TenantID, supplier.ID(cmd.SupplierID))
		if err != nil {
			return err
		}
		if err := sup.RequireStateToPurchase(); err != nil {
			return err
		}
		var b *bill.Bill
		if cmd.BillID != "" {
			if b, err = h.bills.GetByID(ctx, cmd.TenantID, bill.ID(cmd.BillID)); err != nil {
				return err
			}
			if b.SupplierID() != cmd.SupplierID {
				return ErrBillNotOfSupplier
			}
			if b.Status() == bill.StatusCancelled {
				return bill.ErrCancelled
			}
		}
		lines, err := h.stampLines(ctx, cmd, b, sources)
		if err != nil {
			return err
		}
		var prior []*debitnote.DebitNote
		if b != nil {
			if prior, err = h.notes.ListLiveOfBill(ctx, cmd.TenantID, cmd.SupplierID, cmd.BillID); err != nil {
				return fmt.Errorf("issue debit note: %w", err)
			}
		}
		roundOff, err := valueLines(lines, cmd.Reason, b, prior, sup.Details(), companyState)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindDebitNote)
		if err != nil {
			return fmt.Errorf("issue debit note: %w", err)
		}
		number := docnumber.Format(docnumber.KindDebitNote, seq)
		d, err := debitnote.New(debitnote.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor,
			SupplierID: cmd.SupplierID, BillID: cmd.BillID, Reason: cmd.Reason, Lines: lines, RoundOffPaise: roundOff, Now: h.now()})
		if err != nil {
			return err
		}
		if cmd.BillID != "" {
			if err := h.lowerBill(ctx, cmd, d.Amount()); err != nil {
				return err
			}
		}
		if err := h.notes.Add(ctx, d); err != nil {
			return err
		}
		out = IssueDebitNoteResult{NoteID: d.ID(), Number: number, Status: d.Status()}
		return nil
	})
	return out, err
}

// stampLines builds each line from the document it debits: the receipt line of a returned batch, or the
// bill line of a short or rate-difference line.
func (h IssueDebitNoteHandler) stampLines(ctx context.Context, cmd IssueDebitNoteCommand, b *bill.Bill, sources map[string][]string) ([]debitnote.LineInput, error) {
	out := make([]debitnote.LineInput, 0, len(cmd.Lines))
	for i, l := range cmd.Lines {
		var (
			line debitnote.LineInput
			err  error
		)
		if cmd.Reason.ReturnsGoods() {
			line, err = h.goodsLine(ctx, cmd, l, b, sources[l.BatchID])
		} else {
			line, err = billLine(cmd.Reason, l, b)
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		out = append(out, line)
	}
	return out, nil
}

// goodsLine stamps a returned batch from the supplier's receipt line it came in on.
func (h IssueDebitNoteHandler) goodsLine(ctx context.Context, cmd IssueDebitNoteCommand, l DebitNoteLine, b *bill.Bill, sources []string) (debitnote.LineInput, error) {
	if l.BatchID == "" {
		return debitnote.LineInput{}, fmt.Errorf("%w: a goods return names its batch", debitnote.ErrInvalid)
	}
	g, idx, err := h.receiptLine(ctx, cmd, l.BatchID, sources)
	if err != nil {
		return debitnote.LineInput{}, err
	}
	gl := g.Lines()[idx]
	if l.ProductID != "" && l.ProductID != gl.ItemID {
		return debitnote.LineInput{}, ErrItemMismatch
	}
	rate := gl.RatePaise
	if b != nil {
		if bl := slices.IndexFunc(b.Lines(), func(x bill.Line) bool { return x.GRNID == g.ID().String() && x.GRNLineNo == gl.LineNo }); bl >= 0 {
			rate = b.Lines()[bl].NetRatePaise()
		}
	}
	return debitnote.LineInput{ProductID: gl.ItemID, BatchID: l.BatchID, GRNID: g.ID().String(), GRNLineNo: gl.LineNo,
		Description: gl.Description, HSN: gl.HSN, GSTRateBps: gl.GSTRateBps, Qty: l.Qty, RatePaise: rate}, nil
}

// receiptLine finds the supplier's receipt line that brought the units in: the named batch's own, else
// that of a batch re-batched into it (sources, latest first).
func (h IssueDebitNoteHandler) receiptLine(ctx context.Context, cmd IssueDebitNoteCommand, batchID string, sources []string) (*goodsreceipt.GoodsReceipt, int, error) {
	g, err := h.receipts.GetLatestWithBatch(ctx, cmd.TenantID, cmd.SupplierID, batchID, sources...)
	if errors.Is(err, goodsreceipt.ErrNotFound) {
		return nil, 0, ErrBatchNotOfSupplier
	}
	if err != nil {
		return nil, 0, fmt.Errorf("issue debit note: %w", err)
	}
	for _, id := range append([]string{batchID}, sources...) {
		if idx := slices.IndexFunc(g.Lines(), func(x goodsreceipt.Line) bool { return x.BatchID == id }); idx >= 0 {
			return g, idx, nil
		}
	}
	return nil, 0, ErrBatchNotOfSupplier
}

// checkReturn reads where each returned batch's re-batched units came from, then prechecks the return.
func (h IssueDebitNoteHandler) checkReturn(ctx context.Context, cmd IssueDebitNoteCommand) (map[string][]string, error) {
	out := map[string][]string{}
	if !cmd.Reason.ReturnsGoods() {
		return out, nil
	}
	for _, l := range cmd.Lines {
		if _, done := out[l.BatchID]; done || l.BatchID == "" {
			continue
		}
		ids, err := h.quarantine.RebatchedFrom(ctx, cmd.TenantID, l.BatchID)
		if err != nil {
			return nil, fmt.Errorf("issue debit note: %w", err)
		}
		out[l.BatchID] = ids
	}
	return out, h.precheckReturn(ctx, cmd, out)
}

// billLine stamps a short or rate-difference line from the bill line it names, at its rate after discounts.
func billLine(reason debitnote.Reason, l DebitNoteLine, b *bill.Bill) (debitnote.LineInput, error) {
	if l.BatchID != "" {
		return debitnote.LineInput{}, fmt.Errorf("%w: a %s note has no stock lines", debitnote.ErrInvalid, reason)
	}
	if b == nil || l.BillLineNo < 1 || l.BillLineNo > len(b.Lines()) {
		return debitnote.LineInput{}, ErrBillLineRequired
	}
	bl := b.Lines()[l.BillLineNo-1]
	if l.Qty > bl.Qty {
		return debitnote.LineInput{}, fmt.Errorf("%w: %d debited of %d billed", debitnote.ErrInvalid, l.Qty, bl.Qty)
	}
	net := bl.NetRatePaise()
	rate := net
	if reason == debitnote.ReasonRateDifference {
		if l.RatePaise <= 0 || l.RatePaise > net {
			return debitnote.LineInput{}, fmt.Errorf("%w: the rate difference must be above 0 and at most the billed rate after discount %d", debitnote.ErrInvalid, net)
		}
		rate = l.RatePaise
	}
	desc := l.Description
	if desc == "" {
		desc = bl.Description
	}
	return debitnote.LineInput{ProductID: bl.ItemID, GRNID: bl.GRNID, GRNLineNo: bl.GRNLineNo, BillLineNo: l.BillLineNo,
		Description: desc, HSN: bl.HSN, GSTRateBps: bl.GSTRateBps, Qty: l.Qty, RatePaise: rate}, nil
}

func (h IssueDebitNoteHandler) lowerBill(ctx context.Context, cmd IssueDebitNoteCommand, amount int64) error {
	now := h.now()
	return h.bills.UpdateByID(ctx, cmd.TenantID, bill.ID(cmd.BillID), func(b *bill.Bill) (bool, error) {
		if b.SupplierID() != cmd.SupplierID {
			return false, ErrBillNotOfSupplier
		}
		merr := b.ApplyDebit(amount, now)
		return merr == nil, merr
	})
}

// precheckReturn is the early answer for a goods return, read before the transaction (Inventory's batch read must not
// run inside it, like the receipt judge): the supplier exists, every batch named came in from it, and each holds the units
// the note sends back in quarantine ([ErrBatchNotFound], [ErrNotQuarantined]), batches in id order (a batch on two lines
// is asked once, for its sum). Inventory decides again when it sends the units back, and a note that changed in between
// fails Pending to Failed with the reason.
func (h IssueDebitNoteHandler) precheckReturn(ctx context.Context, cmd IssueDebitNoteCommand, sources map[string][]string) error {
	if !cmd.Reason.ReturnsGoods() {
		return nil
	}
	sup, err := h.suppliers.GetByID(ctx, cmd.TenantID, supplier.ID(cmd.SupplierID))
	if err != nil {
		return err
	}
	if err := sup.RequireStateToPurchase(); err != nil {
		return err // before Inventory is asked: the note cannot be issued anyway
	}
	lines, err := h.stampLines(ctx, cmd, nil, sources)
	if err != nil {
		return err
	}
	perBatch := map[string]int64{}
	for _, l := range lines {
		perBatch[l.BatchID] += l.Qty
	}
	batchIDs := make([]string, 0, len(perBatch))
	for id := range perBatch {
		batchIDs = append(batchIDs, id)
	}
	slices.Sort(batchIDs)
	for _, id := range batchIDs {
		held, err := h.quarantine.Quarantined(ctx, cmd.TenantID, id)
		if err != nil {
			return err
		}
		if held < perBatch[id] {
			return fmt.Errorf("%w: batch %s holds %d in quarantine, %d to send back", ErrNotQuarantined, id, held, perBatch[id])
		}
	}
	return nil
}

// ----- record the supplier's credit note ---------------------------------------

// RecordCreditNoteCommand is the input of POST /debit-notes/{id}/credit-notes.
type RecordCreditNoteCommand struct {
	TenantID  tenancy.ID
	NoteID    debitnote.ID
	CreditRef string
}

// RecordCreditNoteResult is empty: the answer is the resource, read by the caller (ADR 0074).
type RecordCreditNoteResult struct{}

// RecordCreditNoteHandler records the supplier's GST credit-note number on a debit note.
type RecordCreditNoteHandler struct {
	notes debitnote.Repository
	now   func() time.Time
}

// NewRecordCreditNoteHandler wires the handler; now is required.
func NewRecordCreditNoteHandler(notes debitnote.Repository, now func() time.Time) RecordCreditNoteHandler {
	if now == nil {
		panic("purchase: now is required")
	}
	return RecordCreditNoteHandler{notes: notes, now: now}
}

// Handle records the reference under the note's row lock; another number than one already recorded is
// debitnote.ErrCreditNoteRecorded.
func (h RecordCreditNoteHandler) Handle(ctx context.Context, cmd RecordCreditNoteCommand) (RecordCreditNoteResult, error) {
	if err := requireTenant("record credit note", cmd.TenantID); err != nil {
		return RecordCreditNoteResult{}, err
	}
	now := h.now()
	err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.NoteID, func(d *debitnote.DebitNote) (bool, error) {
		before := d.Version()
		merr := d.RecordCreditNote(cmd.CreditRef, now)
		return merr == nil && d.Version() != before, merr
	})
	return RecordCreditNoteResult{}, err
}
