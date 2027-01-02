package command

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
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
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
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
//     batch's). What was billed of its receipt lines,
//     net of every live note, is debited at the billing line's value; units not billed (free, or not billed
//     yet) go back as stock, with no money and no GST. A note that names a bill returns only that bill's goods.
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
	// NoteDate is the day the note is dated; zero for today.
	NoteDate   time.Time
	ReasonText string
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
// money). Every line is stamped by the server (rate, HSN, GST and the tax heads through common/gsttax); the named
// bill's outstanding takes the note's value with GST under the bill's lock (the semantic lock of a pending note),
// and what it cannot take is held as the supplier's unapplied credit.
// A goods return is saved Pending, its units checked against the quarantine first (a read before the transaction),
// and its recorded event asks Inventory to send them back; the other reasons are issued at once.
type IssueDebitNoteHandler struct {
	uow        pg.TenantUnitOfWork
	money      MoneyLocker
	notes      debitnote.Repository
	bills      bill.Repository
	receipts   goodsreceipt.Repository
	suppliers  supplier.Repository
	quarantine QuarantineReader
	numbers    docnumber.Allocator
	seller     SellerReader
	now        func() time.Time
	newID      func() debitnote.ID
}

// NewIssueDebitNoteHandler wires the handler; newID is required, now is required.
func NewIssueDebitNoteHandler(uow pg.TenantUnitOfWork, money MoneyLocker, notes debitnote.Repository, bills bill.Repository, receipts goodsreceipt.Repository, suppliers supplier.Repository, quarantine QuarantineReader, numbers docnumber.Allocator, seller SellerReader, now func() time.Time, newID func() debitnote.ID) IssueDebitNoteHandler {
	if newID == nil {
		panic("command: NewIssueDebitNoteHandler newID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return IssueDebitNoteHandler{uow: uow, money: money, notes: notes, bills: bills, receipts: receipts, suppliers: suppliers,
		quarantine: quarantine, numbers: numbers, seller: seller, now: now, newID: newID}
}

// Handle issues the note. Refusals: supplier.ErrNotFound, a company without a GSTIN (*completeness.MissingError), debitnote.ErrInvalid,
// bill.ErrNotFound, ErrBillNotOfSupplier, ErrBillLineRequired, ErrBatchNotOfSupplier, ErrItemMismatch,
// bill.ErrExceedsOutstanding, ErrBatchNotFound, ErrNotQuarantined.
func (h IssueDebitNoteHandler) Handle(ctx context.Context, cmd IssueDebitNoteCommand) (IssueDebitNoteResult, error) {
	if err := requireTenant("issue debit note", cmd.TenantID); err != nil {
		return IssueDebitNoteResult{}, err
	}
	// the seller comes from Identity on a connection of its own, so it is read before the transaction
	seller, err := h.seller.Seller(ctx, cmd.TenantID, company.BusinessDay(h.now()))
	if err != nil {
		return IssueDebitNoteResult{}, fmt.Errorf("issue debit note: %w", err)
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
			if b, err = h.namedBill(ctx, cmd); err != nil {
				return err
			}
		}
		lines, roundOff, err := h.lines(ctx, cmd, b, sources)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindDebitNote)
		if err != nil {
			return fmt.Errorf("issue debit note: %w", err)
		}
		number := docnumber.Format(docnumber.KindDebitNote, seq)
		over := overBill(b, lines, roundOff)
		var billDate time.Time
		if b != nil {
			billDate = b.BillDate()
		}
		d, err := debitnote.New(debitnote.NewInput{NoteDate: cmd.NoteDate, BillDate: billDate, ReasonText: cmd.ReasonText, ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor,
			SupplierID: cmd.SupplierID, BillID: cmd.BillID, Reason: cmd.Reason, Lines: lines, RoundOffPaise: roundOff, OverBillPaise: over,
			Parties: company.Parties{Seller: seller, Supplier: supplierParty(sup.Details())}, Now: h.now()})
		if err != nil {
			return err
		}
		if take := d.Amount() - over; b != nil && take > 0 {
			if err := h.lowerBill(ctx, cmd, take); err != nil {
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

// overBill is what the note is worth beyond what its bill still owes: that becomes credit.
func overBill(b *bill.Bill, lines []debitnote.LineInput, roundOff int64) int64 {
	if b == nil {
		return 0
	}
	amount := roundOff
	for _, l := range lines {
		amount += l.Total()
	}
	return max(amount-b.Outstanding(), 0)
}

// namedBill is the bill the command names: the supplier's own, live and not held.
func (h IssueDebitNoteHandler) namedBill(ctx context.Context, cmd IssueDebitNoteCommand) (*bill.Bill, error) {
	b, err := h.bills.GetByID(ctx, cmd.TenantID, bill.ID(cmd.BillID))
	switch {
	case err != nil:
		return nil, err
	case b.SupplierID() != cmd.SupplierID:
		return nil, ErrBillNotOfSupplier
	case b.Status() == bill.StatusCancelled:
		return nil, bill.ErrCancelled
	case b.Review() == bill.ReviewNeedsReview:
		return nil, bill.ErrNeedsReview
	}
	return b, nil
}

// lines stamps the note's lines, values and taxes them, and returns them with the round-off the note carries.
// Both what the live notes took of the supplier's bills and of its receipts bound them.
func (h IssueDebitNoteHandler) lines(ctx context.Context, cmd IssueDebitNoteCommand, b *bill.Bill, sources map[string][]string) ([]debitnote.LineInput, int64, error) {
	var grnIDs []string
	if b != nil {
		for _, l := range b.Lines() {
			grnIDs = append(grnIDs, l.GRNID)
		}
	}
	cands := make([][]receiptLine, len(cmd.Lines))
	if cmd.Reason.ReturnsGoods() {
		for i, l := range cmd.Lines {
			var err error
			if cands[i], err = h.receiptLines(ctx, cmd, l, sources[l.BatchID]); err != nil {
				return nil, 0, fmt.Errorf("line %d: %w", i+1, err)
			}
			for _, c := range cands[i] {
				grnIDs = append(grnIDs, c.grnID)
			}
		}
	}
	bills, err := h.bills.ListLiveByReceipts(ctx, cmd.TenantID, cmd.SupplierID, grnIDs)
	if err != nil {
		return nil, 0, fmt.Errorf("issue debit note: %w", err)
	}
	if b != nil && !slices.ContainsFunc(bills, func(x *bill.Bill) bool { return x.ID() == b.ID() }) {
		bills = append(bills, b)
	}
	prior, err := h.notes.ListLiveOfSupplier(ctx, cmd.TenantID, cmd.SupplierID)
	if err != nil {
		return nil, 0, fmt.Errorf("issue debit note: %w", err)
	}
	ledger := debitnote.NewLedger(debitnote.SlotsOf(bills), prior)
	var lines []debitnote.LineInput
	if cmd.Reason.ReturnsGoods() {
		for i, l := range cmd.Lines {
			returned, err := returnLines(cmd, l, cands[i], b, bills, ledger)
			if err != nil {
				return nil, 0, fmt.Errorf("line %d: %w", i+1, err)
			}
			lines = append(lines, returned...)
		}
	} else {
		for i, l := range cmd.Lines {
			line, err := billLine(cmd.Reason, l, b)
			if err != nil {
				return nil, 0, fmt.Errorf("line %d: %w", i+1, err)
			}
			lines = append(lines, line)
		}
		if err := valueClaims(lines, cmd.Reason, b, ledger); err != nil {
			return nil, 0, err
		}
	}
	return lines, roundOffOf(lines, cmd.Reason, b, prior, ledger), nil
}

// receiptLine is a receipt line that brought units of a returned batch in.
type receiptLine struct {
	grnID string
	line  goodsreceipt.Line
}

// receiptLines finds the supplier's receipt lines that brought the units in: those of the named batch first,
// then those of batches re-batched into it (sources).
func (h IssueDebitNoteHandler) receiptLines(ctx context.Context, cmd IssueDebitNoteCommand, l DebitNoteLine, sources []string) ([]receiptLine, error) {
	if l.BatchID == "" {
		return nil, fmt.Errorf("%w: a goods return names its batch", debitnote.ErrInvalid)
	}
	if l.Qty < 1 || l.Qty > validate.MaxQty {
		return nil, fmt.Errorf("%w: qty %d is out of range", debitnote.ErrInvalid, l.Qty)
	}
	receipts, err := h.receipts.ListReceivedWithBatch(ctx, cmd.TenantID, cmd.SupplierID, l.BatchID, sources...)
	if err != nil {
		return nil, fmt.Errorf("issue debit note: %w", err)
	}
	var out []receiptLine
	for _, id := range append([]string{l.BatchID}, sources...) {
		for _, g := range receipts {
			for _, gl := range g.Lines() {
				if gl.BatchID == id {
					out = append(out, receiptLine{g.ID().String(), gl})
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, ErrBatchNotOfSupplier
	}
	if l.ProductID != "" && l.ProductID != out[0].line.ItemID {
		return nil, ErrItemMismatch
	}
	return out, nil
}

func billOf(bills []*bill.Bill, s debitnote.Slot) *bill.Bill {
	return bills[slices.IndexFunc(bills, func(x *bill.Bill) bool { return x.ID().String() == s.BillID })]
}

func billLineOf(bills []*bill.Bill, s debitnote.Slot) bill.Line {
	return billOf(bills, s).Lines()[s.BillLine-1]
}

// spentSlot: a bill line whose whole value is debited owes nothing more, so its units go back as stock only.
func spentSlot(ledger *debitnote.Ledger, bills []*bill.Bill, s debitnote.Slot) bool {
	return ledger.Taken(s.BillID, s.BillLine).AllPaise >= billLineOf(bills, s).TaxablePaise
}

// unpaidUnits are the receipt line's paid units still to be returned for money.
func unpaidUnits(ledger *debitnote.Ledger, bills []*bill.Bill, c receiptLine) int64 {
	var owed int64
	for _, s := range ledger.Slots(c.grnID, c.line.LineNo) {
		if !spentSlot(ledger, bills, s) {
			owed += max(s.Qty-ledger.Taken(s.BillID, s.BillLine).Qty, 0)
		}
	}
	return min(owed, max(c.line.BilledQty-ledger.Units(c.grnID, c.line.LineNo).Paid, 0))
}

// returnLines draws one returned quantity from its receipt lines. No more goes back than a line brought in,
// free units included, less what live notes already returned. Units still billed go first, each worth its bill
// line's value; the rest go back as stock only, with no money and no GST. A note that names a bill returns only
// goods of receipt lines that bill billed, and takes money for its units only.
func returnLines(cmd IssueDebitNoteCommand, l DebitNoteLine, cands []receiptLine, b *bill.Bill, bills []*bill.Bill, ledger *debitnote.Ledger) ([]debitnote.LineInput, error) {
	var out []debitnote.LineInput
	left, onBill := l.Qty, false
	add := func(line debitnote.LineInput) {
		ledger.Add(cmd.BillID, cmd.Reason, line)
		out = append(out, line)
		left -= line.Qty
	}
	stamp := func(c receiptLine, qty int64) debitnote.LineInput {
		return debitnote.LineInput{ProductID: c.line.ItemID, BatchID: l.BatchID, GRNID: c.grnID, GRNLineNo: c.line.LineNo,
			Description: c.line.Description, HSN: c.line.HSN, GSTRateBps: c.line.GSTRateBps, Qty: qty}
	}
	slotsFor := func(c receiptLine) []debitnote.Slot {
		return slices.DeleteFunc(ledger.Slots(c.grnID, c.line.LineNo), func(s debitnote.Slot) bool { return b != nil && s.BillID != cmd.BillID })
	}
	returnable := func(c receiptLine) int64 {
		return c.line.ReceivedQty + c.line.FreeQty - ledger.Units(c.grnID, c.line.LineNo).All
	}

	for _, c := range cands { // billed units
		slots := slotsFor(c)
		onBill = onBill || len(slots) > 0
		for _, s := range slots {
			before := ledger.Taken(s.BillID, s.BillLine)
			qty := min(left, returnable(c), unpaidUnits(ledger, bills, c), s.Qty-before.Qty)
			if qty <= 0 || spentSlot(ledger, bills, s) {
				continue
			}
			// a note drawing on a held bill is refused too: its rate is not agreed yet
			x := billOf(bills, s)
			if x.Review() == bill.ReviewNeedsReview {
				return nil, bill.ErrNeedsReview
			}
			whole := x.Lines()[s.BillLine-1]
			line := stamp(c, qty)
			line.HSN, line.GSTRateBps, line.RatePaise = whole.HSN, whole.GSTRateBps, whole.NetRatePaise()
			line.ITCIneligible = !x.ITCEligible()
			line.TaxablePaise = qty * line.RatePaise
			if b != nil {
				line.BillLineNo = s.BillLine
			}
			if err := valueBilled(&line, cmd.Reason, whole, before); err != nil {
				return nil, fmt.Errorf("%w: %w", debitnote.ErrInvalid, err)
			}
			if line.TaxablePaise == 0 {
				line.RatePaise = 0 // the line's value is all debited already
			} else if x.Supplier().GSTIN != "" {
				if err := taxLine(&line, before, x.SupplierState(), x.CompanyState()); err != nil {
					return nil, fmt.Errorf("%w: %w", debitnote.ErrInvalid, err)
				}
			}
			add(line)
		}
	}
	for _, c := range cands { // free and unbilled units
		if b != nil && len(slotsFor(c)) == 0 {
			continue
		}
		if qty := min(left, returnable(c)-unpaidUnits(ledger, bills, c)); qty > 0 {
			add(stamp(c, qty))
		}
	}
	if b != nil && !onBill {
		return nil, fmt.Errorf("%w: the goods are not on the named bill", debitnote.ErrInvalid)
	}
	if left > 0 {
		return nil, fmt.Errorf("%w: only %d of %d are left to return against what was received and billed", debitnote.ErrInvalid, l.Qty-left, l.Qty)
	}
	return out, nil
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
	perBatch := map[string]int64{}
	for i, l := range cmd.Lines {
		if _, err := h.receiptLines(ctx, cmd, l, sources[l.BatchID]); err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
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
	TenantID   tenancy.ID
	NoteID     debitnote.ID
	CreditNote debitnote.CreditNote
}

// RecordCreditNoteResult is empty: the answer is the resource, read by the caller (ADR 0074).
type RecordCreditNoteResult struct{}

// RecordCreditNoteHandler records or corrects the supplier's GST credit note on a debit note.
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

// Handle records the credit note under the note's row lock.
func (h RecordCreditNoteHandler) Handle(ctx context.Context, cmd RecordCreditNoteCommand) (RecordCreditNoteResult, error) {
	if err := requireTenant("record credit note", cmd.TenantID); err != nil {
		return RecordCreditNoteResult{}, err
	}
	now := h.now()
	err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.NoteID, func(d *debitnote.DebitNote) (bool, error) {
		before := d.Version()
		merr := d.RecordCreditNote(cmd.CreditNote, now)
		return merr == nil && d.Version() != before, merr
	})
	return RecordCreditNoteResult{}, err
}
