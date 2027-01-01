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
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// ReceiptLine is one line a person typed on a goods receipt. Against an order a line names the order
// line it receives and may leave its rate empty (the order's rate stands); the master facts are stamped.
type ReceiptLine struct {
	Kind        goodsreceipt.LineKind
	ItemID      string
	POLineNo    int
	BatchNumber string
	MfgDate     time.Time
	ExpiryDate  time.Time
	MRPPaise    int64
	RatePaise   int64
	ReceivedQty int64
	FreeQty     int64
	RejectedQty int64
	// The maker printed on the batch, read for a new batch of a medicine from a supplier that is not
	// its manufacturer (a manufacturer is the maker of what it delivers). An empty name falls back to
	// the product's manufacturer; the licence has no default.
	ManufacturerName           string
	ManufacturingLicenceNumber string
}

// PostGoodsReceiptCommand is the input of POST /purchase/goods-receipts. The caller's right to post
// without an order (purchase.receipts.direct) is decided at the route.
type PostGoodsReceiptCommand struct {
	TenantID        tenancy.ID
	Actor           memberid.ID
	SupplierID      string
	PurchaseOrderID string
	SupplierRef     string
	ReceivedOn      time.Time
	Notes           string
	Lines           []ReceiptLine
}

// PostGoodsReceiptResult carries the receipt's id, its number, its status and the non-fatal warnings Inventory's
// judge reported. The status is pending when a product line takes units in: Inventory has yet to say yes.
type PostGoodsReceiptResult struct {
	ReceiptID goodsreceipt.ID
	Number    string
	Status    goodsreceipt.Status
	Warnings  []string
}

// PostGoodsReceiptHandler posts a goods receipt. Before its transaction it asks Inventory's judge which product
// lines it would refuse (a mistyped MRP or expiry, a missing maker are still answered on the line). Then ONE
// tenant transaction, in this lock order: the order (its received quantities are the over-receipt guard, and
// the semantic lock of a pending receipt), then the receipt row. A receipt with a product line taking units is
// saved Pending, and its recorded event asks Inventory to take the stock in; one without is received at once
// and moves its packing material now. Rejected units never enter stock.
type PostGoodsReceiptHandler struct {
	uow       pg.TenantUnitOfWork
	lock      MaterialLocker
	receipts  goodsreceipt.Repository
	orders    purchaseorder.Repository
	suppliers supplier.Repository
	materials material.Repository
	judge     ReceiptAssessor
	stamper   itemStamper
	numbers   docnumber.Allocator
	limits    TolerancesReader
	now       func() time.Time
	newID     func() goodsreceipt.ID
	newMoveID func() string
}

// NewPostGoodsReceiptHandler wires the handler; the judge, the tolerances (the over-receipt allowance) and both ID
// factories are required, now is required.
func NewPostGoodsReceiptHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, receipts goodsreceipt.Repository, orders purchaseorder.Repository, suppliers supplier.Repository, materials material.Repository, products ProductFinder, judge ReceiptAssessor, numbers docnumber.Allocator, limits TolerancesReader, now func() time.Time, newID func() goodsreceipt.ID, newMoveID func() string) PostGoodsReceiptHandler {
	if newID == nil || newMoveID == nil || limits == nil || judge == nil {
		panic("command: NewPostGoodsReceiptHandler judge, tolerances and ID factories required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return PostGoodsReceiptHandler{uow: uow, lock: lock, receipts: receipts, orders: orders, suppliers: suppliers, materials: materials, judge: judge,
		stamper: itemStamper{products: products, materials: materials}, numbers: numbers, limits: limits, now: now, newID: newID, newMoveID: newMoveID}
}

// Handle posts the receipt. Refusals: supplier.ErrNotFound, ErrSupplierInactive, a [*LineError] (a
// medicine line of a packing or other supplier; a new batch whose maker or dates Inventory refuses), a
// [*completeness.MissingError] (a medicine line of a supplier without a licence it needs: action
// receiving_goods), ErrWrongSupplier, purchaseorder.ErrNotReceivable /
// ErrOverReceipt, ErrItemMismatch, goodsreceipt.ErrInvalid, ErrBatchMismatch, ErrBatchExpired, ErrBatchInvalid, and
// the product / material refusals. On any error nothing is written.
func (h PostGoodsReceiptHandler) Handle(ctx context.Context, cmd PostGoodsReceiptCommand) (PostGoodsReceiptResult, error) {
	if err := requireTenant("post goods receipt", cmd.TenantID); err != nil {
		return PostGoodsReceiptResult{}, err
	}
	sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.SupplierID)
	if err != nil {
		return PostGoodsReceiptResult{}, err
	}
	for i, l := range cmd.Lines {
		if err := mayDeliver(sup, i, l); err != nil {
			return PostGoodsReceiptResult{}, err
		}
	}
	warnings, err := h.judgeLines(ctx, cmd, sup)
	if err != nil {
		return PostGoodsReceiptResult{}, err
	}
	var out PostGoodsReceiptResult
	err = h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		// the company's packing-material lock is the transaction's first lock ([MaterialLocker])
		if slices.ContainsFunc(cmd.Lines, func(l ReceiptLine) bool { return l.Kind == goodsreceipt.LineMaterial }) {
			if err := h.lock.LockMaterials(ctx, cmd.TenantID); err != nil {
				return err
			}
		}
		// the duplicate guard answers before the order is locked: the same delivery booked by the purchase
		// team and the godown is refused with the receipt that booked it (the keys' primary key on insert
		// stays the final guard)
		if err := h.refuseBooked(ctx, cmd); err != nil {
			return err
		}
		lines, err := h.resolveLines(ctx, cmd, sup)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindGoodsReceipt)
		if err != nil {
			return fmt.Errorf("post goods receipt: %w", err)
		}
		number := docnumber.Format(docnumber.KindGoodsReceipt, seq)
		g, err := goodsreceipt.New(goodsreceipt.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor,
			SupplierID: cmd.SupplierID, PurchaseOrderID: cmd.PurchaseOrderID, SupplierRef: cmd.SupplierRef, ReceivedOn: cmd.ReceivedOn,
			Notes: cmd.Notes, Lines: lines, Now: h.now()})
		if err != nil {
			return err
		}
		// a material accepted while active completes even if it is deactivated before Inventory answers, so the
		// check is made now, for a pending receipt and a received one alike
		if err := requireActiveMaterials(ctx, h.materials, cmd.TenantID, g.Lines()); err != nil {
			return err
		}
		if g.Status() == goodsreceipt.StatusReceived {
			if err := moveMaterials(ctx, h.materials, g, cmd.Actor, h.newMoveID, h.now(), true); err != nil {
				return err
			}
		}
		if err := h.receipts.Add(ctx, g); err != nil {
			return err
		}
		out = PostGoodsReceiptResult{ReceiptID: g.ID(), Number: number, Status: g.Status(), Warnings: warnings}
		return nil
	})
	return out, err
}

// judgeLines asks Inventory which product lines taking units it would refuse and answers the first refusal in
// line order as the error the line deserves; the warnings of the lines it accepts are returned. A line that takes
// no units (every unit rejected) is not asked: nothing of it comes in, so there is no batch to judge.
func (h PostGoodsReceiptHandler) judgeLines(ctx context.Context, cmd PostGoodsReceiptCommand, sup *supplier.Supplier) ([]string, error) {
	var poLines []purchaseorder.Line
	if cmd.PurchaseOrderID != "" {
		// an unlocked read, only for the rate a line without one takes from its order line; the transaction
		// re-reads the order under its lock and refuses a missing or foreign one
		switch po, err := h.orders.GetByID(ctx, cmd.TenantID, purchaseorder.ID(cmd.PurchaseOrderID)); {
		case err == nil:
			poLines = po.Lines()
		case !errors.Is(err, purchaseorder.ErrNotFound):
			return nil, fmt.Errorf("post goods receipt: order rates: %w", err)
		}
	}
	var asked []JudgedLine
	for i, l := range cmd.Lines {
		qty := l.ReceivedQty + l.FreeQty
		if l.Kind != goodsreceipt.LineProduct || qty <= 0 {
			continue
		}
		maker, licence := sup.BatchMaker(l.ManufacturerName, l.ManufacturingLicenceNumber)
		rate := l.RatePaise
		if rate == 0 && l.POLineNo > 0 && l.POLineNo <= len(poLines) {
			rate = poLines[l.POLineNo-1].RatePaise
		}
		landed := goodsreceipt.Line{RatePaise: rate, ReceivedQty: l.ReceivedQty, FreeQty: l.FreeQty}.LandedRatePaise()
		asked = append(asked, JudgedLine{LineNo: i + 1, ProductID: l.ItemID, BatchNumber: l.BatchNumber, ManufactureDate: l.MfgDate,
			ExpiryDate: l.ExpiryDate, ManufacturerName: maker, ManufacturingLicenceNumber: licence, MRPPaise: l.MRPPaise, LandedRatePaise: landed, Quantity: qty})
	}
	if len(asked) == 0 {
		return nil, nil
	}
	verdicts, err := h.judge.JudgeReceipt(ctx, cmd.TenantID, asked)
	if err != nil {
		return nil, fmt.Errorf("post goods receipt: judge: %w", err)
	}
	if len(verdicts) != len(asked) {
		return nil, fmt.Errorf("post goods receipt: judge answered %d lines of %d", len(verdicts), len(asked))
	}
	var warnings []string
	for _, v := range verdicts {
		if err := refusalOf(v); err != nil {
			return nil, err
		}
		warnings = append(warnings, v.Warnings...)
	}
	return dedupe(warnings), nil
}

// refusalOf is the error a refusing verdict answers: a maker refusal on its field of the line, the sentinels for
// the rest. nil for an accepted line.
func refusalOf(v LineVerdict) error {
	switch goodsreceipt.FailureCode(v.Code) {
	case "":
		return nil
	case goodsreceipt.FailureInvalidBatch:
		if v.Field != "" {
			return &LineError{Index: v.LineNo - 1, Field: v.Field, Code: v.FieldCode}
		}
		return fmt.Errorf("line %d: %w", v.LineNo, ErrBatchInvalid)
	case goodsreceipt.FailureProductNotFound:
		return fmt.Errorf("line %d: %w", v.LineNo, ErrProductNotFound)
	case goodsreceipt.FailureProductInactive:
		return fmt.Errorf("line %d: %w", v.LineNo, ErrProductInactive)
	case goodsreceipt.FailureBatchMismatch:
		return fmt.Errorf("line %d: %w", v.LineNo, ErrBatchMismatch)
	case goodsreceipt.FailureBatchExpired:
		return fmt.Errorf("line %d: %w", v.LineNo, ErrBatchExpired)
	}
	// a code outside the closed list is a contract bug between the modules, never the caller's mistake: a 500
	return fmt.Errorf("line %d: judge answered the unknown code %q", v.LineNo, v.Code)
}

// refuseBooked answers [*goodsreceipt.DuplicateError] when a delivered line of the supplier's challan
// is already booked.
func (h PostGoodsReceiptHandler) refuseBooked(ctx context.Context, cmd PostGoodsReceiptCommand) error {
	keys := make([]string, 0, len(cmd.Lines))
	for _, l := range cmd.Lines {
		keys = append(keys, goodsreceipt.LineKey(cmd.PurchaseOrderID, l.POLineNo, l.Kind, l.ItemID, l.BatchNumber))
	}
	seq, found, err := h.receipts.GetBooking(ctx, cmd.TenantID, cmd.SupplierID, goodsreceipt.RefKey(cmd.SupplierRef), keys)
	if err != nil {
		return fmt.Errorf("post goods receipt: %w", err)
	}
	if found {
		return &goodsreceipt.DuplicateError{NumberSeq: seq}
	}
	return nil
}

// resolveLines locks the order (when there is one) and applies the receipt to it, then stamps every
// line from the order line or from the master, and the maker printed on a medicine line.
func (h PostGoodsReceiptHandler) resolveLines(ctx context.Context, cmd PostGoodsReceiptCommand, sup *supplier.Supplier) ([]goodsreceipt.LineInput, error) {
	var poLines []purchaseorder.Line
	if cmd.PurchaseOrderID != "" {
		limits, err := h.limits.PurchaseTolerances(ctx, cmd.TenantID)
		if err != nil {
			return nil, fmt.Errorf("post goods receipt: tolerances: %w", err)
		}
		err = h.orders.UpdateByID(ctx, cmd.TenantID, purchaseorder.ID(cmd.PurchaseOrderID), func(po *purchaseorder.PurchaseOrder) (bool, error) {
			if po.SupplierID() != cmd.SupplierID {
				return false, ErrWrongSupplier
			}
			rs := make([]purchaseorder.LineReceipt, 0, len(cmd.Lines))
			for _, l := range cmd.Lines {
				pl, ok := po.Line(l.POLineNo)
				if !ok || string(pl.Kind) != string(l.Kind) || pl.ItemID != l.ItemID {
					return false, fmt.Errorf("%w: order line %d", ErrItemMismatch, l.POLineNo)
				}
				rs = append(rs, purchaseorder.LineReceipt{LineNo: l.POLineNo, Qty: l.ReceivedQty, Free: l.FreeQty})
			}
			if err := po.ApplyReceipt(rs, limits.OverReceiptBps, h.now()); err != nil {
				return false, err
			}
			poLines = po.Lines()
			return true, nil
		})
		if err != nil {
			return nil, err
		}
	}
	out := make([]goodsreceipt.LineInput, 0, len(cmd.Lines))
	for _, l := range cmd.Lines {
		in := goodsreceipt.LineInput{Kind: l.Kind, ItemID: l.ItemID, POLineNo: l.POLineNo, BatchNumber: l.BatchNumber, MfgDate: l.MfgDate,
			ExpiryDate: l.ExpiryDate, MRPPaise: l.MRPPaise, RatePaise: l.RatePaise, ReceivedQty: l.ReceivedQty, FreeQty: l.FreeQty, RejectedQty: l.RejectedQty}
		if l.Kind == goodsreceipt.LineProduct {
			in.ManufacturerName, in.ManufacturingLicenceNumber = sup.BatchMaker(l.ManufacturerName, l.ManufacturingLicenceNumber)
		}
		if l.POLineNo > 0 && l.POLineNo <= len(poLines) {
			pl := poLines[l.POLineNo-1]
			in.Description, in.HSN, in.GSTRateBps = pl.Description, pl.HSN, pl.GSTRateBps
			if in.RatePaise == 0 {
				in.RatePaise = pl.RatePaise
			}
		} else {
			f, err := h.stamper.activeFacts(ctx, cmd.TenantID, string(l.Kind), l.ItemID)
			if err != nil {
				return nil, err
			}
			in.Description, in.HSN, in.GSTRateBps = f.Name, f.HSN, f.GSTRateBps
		}
		out = append(out, in)
	}
	return out, nil
}

// requireActiveMaterials refuses a receipt that names a packing material that is unknown or inactive: the one check
// a material line is judged by, made when the receipt is posted.
func requireActiveMaterials(ctx context.Context, materials material.Repository, tenantID tenancy.ID, lines []goodsreceipt.Line) error {
	for _, l := range lines {
		if l.Kind != goodsreceipt.LineMaterial {
			continue
		}
		m, err := materials.GetByID(ctx, tenantID, material.ID(l.ItemID))
		if err != nil {
			return fmt.Errorf("line %d: %w", l.LineNo, err)
		}
		if !m.IsActive() {
			return fmt.Errorf("line %d: %w", l.LineNo, material.ErrInactive)
		}
	}
	return nil
}

// moveMaterials takes the packing-material lines of a received receipt into the material ledger, in a fixed order
// (item) so two receipts touching the same items lock them in the same order. A material accepted while active
// completes even if it was deactivated since ([material.Material.ApplyPostedReceipt]), so this step cannot refuse
// for it; it runs when the receipt is received: at post (strict: the active check is made under the material's lock), or
// when Inventory took the product lines in (never refusing).
func moveMaterials(ctx context.Context, materials material.Repository, g *goodsreceipt.GoodsReceipt, actor memberid.ID, newMoveID func() string, now time.Time, strict bool) error {
	lines := g.Lines()
	slices.SortFunc(lines, func(a, b goodsreceipt.Line) int { return compareStrings(a.ItemID, b.ItemID) })
	number := docnumber.Format(docnumber.KindGoodsReceipt, g.NumberSeq())
	for _, l := range lines {
		qty := l.ReceivedQty + l.FreeQty
		if l.Kind != goodsreceipt.LineMaterial || qty == 0 {
			continue
		}
		err := materials.UpdateByID(ctx, g.TenantID(), material.ID(l.ItemID), func(m *material.Material) (bool, error) {
			if strict {
				// received at post: the material is checked under its lock, as a material-only receipt always was
				merr := m.Apply(material.MovementReceipt, qty, number, actor, newMoveID(), now)
				return merr == nil, merr
			}
			merr := m.ApplyPostedReceipt(qty, number, actor, newMoveID(), now)
			return merr == nil, merr
		})
		if err != nil {
			return fmt.Errorf("line %d: %w", l.LineNo, err)
		}
	}
	return nil
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func dedupe(in []string) []string {
	slices.Sort(in)
	return slices.Compact(in)
}

// mayDeliver is nil when the supplier may deliver line i: a medicine comes only from a kind that sells
// medicines ([refuseMedicineFrom]) holding the licences its kind needs (the [*completeness.MissingError],
// action receiving_goods).
func mayDeliver(sup *supplier.Supplier, i int, l ReceiptLine) error {
	if l.Kind != goodsreceipt.LineProduct {
		return nil
	}
	if err := refuseMedicineFrom(sup, i, true); err != nil {
		return err
	}
	return sup.RequireLicencesToReceive()
}
