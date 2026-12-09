package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

// The codes of a refused receipt line ([ReceiptLineError]).
const (
	// CodeSupplierKindCannotSupplyMedicine — a packing or other supplier delivers no medicine.
	CodeSupplierKindCannotSupplyMedicine = "supplier_kind_cannot_supply_medicine"
	// CodeRequired — the line lacks a member its new batch needs (the printed maker).
	CodeRequired = "required"
)

// ReceiptLineError refuses one line of a goods receipt on one of its members: Index is the line's
// position in the request (0-based), Field the member, Code why (422 validation_failed,
// errors["lines[Index].Field"] = [Code]).
type ReceiptLineError struct {
	Index int
	Field string
	Code  string
}

func (e *ReceiptLineError) Error() string {
	return fmt.Sprintf("post goods receipt: lines[%d].%s: %s", e.Index, e.Field, e.Code)
}

// PostGoodsReceiptCommand is the input of POST /purchase/goods-receipts. The caller's right to post
// without an order (purchase.receipts.direct) is decided at the route.
type PostGoodsReceiptCommand struct {
	TenantID        tenant.ID
	Actor           membership.ID
	SupplierID      string
	PurchaseOrderID string
	SupplierRef     string
	ReceivedOn      time.Time
	Notes           string
	Lines           []ReceiptLine
}

// PostGoodsReceiptResult carries the receipt's id, its number and the non-fatal warnings of the stock step.
type PostGoodsReceiptResult struct {
	ReceiptID goodsreceipt.ID
	Number    string
	Warnings  []string
}

// PostGoodsReceiptHandler posts a goods receipt: ONE tenant transaction, in this lock order: the order
// (its received quantities are the over-receipt guard), then each line's stock, then the receipt row.
// Stock moves through Inventory's own step (the batch is found or created, accepted plus free units go
// in as one inbound movement carrying the receipt number); packing material moves through the material
// ledger. Rejected units never enter stock.
type PostGoodsReceiptHandler struct {
	uow       pg.TenantUnitOfWork
	receipts  goodsreceipt.Repository
	orders    purchaseorder.Repository
	suppliers supplier.Repository
	materials material.Repository
	stock     StockReceiver
	stamper   itemStamper
	numbers   docnumber.Allocator
	limits    TolerancesReader
	now       func() time.Time
	newID     func() goodsreceipt.ID
	newMoveID func() string
}

// NewPostGoodsReceiptHandler wires the handler; the tolerances (the over-receipt allowance) and both ID
// factories are required, now nil → time.Now.
func NewPostGoodsReceiptHandler(uow pg.TenantUnitOfWork, receipts goodsreceipt.Repository, orders purchaseorder.Repository, suppliers supplier.Repository, materials material.Repository, products ProductFinder, stock StockReceiver, numbers docnumber.Allocator, limits TolerancesReader, now func() time.Time, newID func() goodsreceipt.ID, newMoveID func() string) PostGoodsReceiptHandler {
	if newID == nil || newMoveID == nil || limits == nil {
		panic("command: NewPostGoodsReceiptHandler tolerances and ID factories required")
	}
	if now == nil {
		now = time.Now
	}
	return PostGoodsReceiptHandler{uow: uow, receipts: receipts, orders: orders, suppliers: suppliers, materials: materials, stock: stock,
		stamper: itemStamper{products: products, materials: materials}, numbers: numbers, limits: limits, now: now, newID: newID, newMoveID: newMoveID}
}

// Handle posts the receipt. Refusals: supplier.ErrNotFound, ErrSupplierInactive, a [*ReceiptLineError] (a
// medicine line of a packing or other supplier; a new batch whose maker is unknown), a
// [*completeness.MissingError] (a medicine line of a supplier without a licence it needs: action
// receiving_goods), ErrWrongSupplier, purchaseorder.ErrNotReceivable /
// ErrOverReceipt, ErrItemMismatch, goodsreceipt.ErrInvalid, ErrBatchMismatch, ErrBatchExpired, and the
// product / material refusals. On any error nothing is written.
func (h PostGoodsReceiptHandler) Handle(ctx context.Context, cmd PostGoodsReceiptCommand) (PostGoodsReceiptResult, error) {
	if err := requireTenant("post goods receipt", cmd.TenantID); err != nil {
		return PostGoodsReceiptResult{}, err
	}
	var out PostGoodsReceiptResult
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.SupplierID)
		if err != nil {
			return err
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
		warnings, err := h.moveStock(ctx, cmd, sup, g, number)
		if err != nil {
			return err
		}
		if err := h.receipts.Add(ctx, g); err != nil {
			return err
		}
		out = PostGoodsReceiptResult{ReceiptID: g.ID(), Number: number, Warnings: warnings}
		return nil
	})
	return out, err
}

// refuseBooked answers [*goodsreceipt.DuplicateError] when a delivered line of the supplier's challan
// is already booked.
func (h PostGoodsReceiptHandler) refuseBooked(ctx context.Context, cmd PostGoodsReceiptCommand) error {
	keys := make([]string, 0, len(cmd.Lines))
	for _, l := range cmd.Lines {
		keys = append(keys, goodsreceipt.LineKey(cmd.PurchaseOrderID, l.POLineNo, l.Kind, l.ItemID, l.BatchNumber))
	}
	seq, found, err := h.receipts.FindBooking(ctx, cmd.TenantID, cmd.SupplierID, goodsreceipt.RefKey(cmd.SupplierRef), keys)
	if err != nil {
		return fmt.Errorf("post goods receipt: %w", err)
	}
	if found {
		return &goodsreceipt.DuplicateError{NumberSeq: seq}
	}
	return nil
}

// resolveLines locks the order (when there is one) and applies the receipt to it, then stamps every
// line from the order line or from the master.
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
	for i, l := range cmd.Lines {
		if err := mayDeliver(sup, i, l); err != nil {
			return nil, err
		}
		in := goodsreceipt.LineInput{Kind: l.Kind, ItemID: l.ItemID, POLineNo: l.POLineNo, BatchNumber: l.BatchNumber, MfgDate: l.MfgDate,
			ExpiryDate: l.ExpiryDate, MRPPaise: l.MRPPaise, RatePaise: l.RatePaise, ReceivedQty: l.ReceivedQty, FreeQty: l.FreeQty, RejectedQty: l.RejectedQty}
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

// moveStock takes every line's accepted plus free units into stock, in a fixed order (kind, item,
// batch) so two receipts touching the same items lock them in the same order.
func (h PostGoodsReceiptHandler) moveStock(ctx context.Context, cmd PostGoodsReceiptCommand, sup *supplier.Supplier, g *goodsreceipt.GoodsReceipt, number string) ([]string, error) {
	lines := g.Lines()
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		la, lb := lines[a], lines[b]
		if c := compareStrings(string(la.Kind), string(lb.Kind)); c != 0 {
			return c
		}
		if c := compareStrings(la.ItemID, lb.ItemID); c != 0 {
			return c
		}
		return compareStrings(la.BatchNumber, lb.BatchNumber)
	})
	var warnings []string
	for _, i := range order {
		l := lines[i]
		qty := l.ReceivedQty + l.FreeQty
		if qty == 0 {
			continue // everything was rejected: nothing enters stock
		}
		switch l.Kind {
		case goodsreceipt.LineProduct:
			maker, licence := batchMaker(sup, cmd.Lines[l.LineNo-1])
			res, err := h.stock.ReceiveStock(ctx, ReceiveStockRequest{TenantID: cmd.TenantID, Actor: cmd.Actor, ProductID: l.ItemID,
				BatchNumber: l.BatchNumber, ManufactureDate: l.MfgDate, ExpiryDate: l.ExpiryDate, ManufacturerName: maker,
				ManufacturingLicenceNumber: licence, MRPPaise: l.MRPPaise, LandedRatePaise: l.LandedRatePaise(),
				Quantity: qty, Reference: number})
			if mr, ok := errors.AsType[*MakerRequiredError](err); ok {
				return nil, &ReceiptLineError{Index: l.LineNo - 1, Field: mr.Field, Code: CodeRequired}
			}
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", l.LineNo, err)
			}
			g.AttachBatch(l.LineNo, res.BatchID)
			warnings = append(warnings, res.Warnings...)
		case goodsreceipt.LineMaterial:
			err := h.materials.UpdateByID(ctx, cmd.TenantID, material.ID(l.ItemID), func(m *material.Material) (bool, error) {
				merr := m.Apply(material.MovementReceipt, qty, number, cmd.Actor, h.newMoveID(), h.now())
				return merr == nil, merr
			})
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", l.LineNo, err)
			}
		default:
			return nil, errors.New("post goods receipt: unknown line kind")
		}
	}
	return dedupe(warnings), nil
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
// medicines ([*ReceiptLineError] on product_id) holding the licences its kind needs (the
// [*completeness.MissingError], action receiving_goods).
func mayDeliver(sup *supplier.Supplier, i int, l ReceiptLine) error {
	if l.Kind != goodsreceipt.LineProduct {
		return nil
	}
	if !sup.Details().Kind.SuppliesMedicine() {
		return &ReceiptLineError{Index: i, Field: "product_id", Code: CodeSupplierKindCannotSupplyMedicine}
	}
	return sup.RequireLicencesToReceive()
}

// batchMaker is the maker a new batch of a medicine line carries: a manufacturer is the maker of what
// it delivers; any other supplier's line names the maker printed on the batch.
func batchMaker(sup *supplier.Supplier, l ReceiptLine) (name, licence string) {
	if d := sup.Details(); d.Kind == supplier.KindManufacturer {
		return d.Name, d.MfgLicence
	}
	return l.ManufacturerName, l.ManufacturingLicenceNumber
}
