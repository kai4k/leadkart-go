// Package receiving is the domain service of a new batch with its inbound stock: the one rule set
// of every way a batch comes into being with units on it (a batch added by hand with opening stock, a
// goods receipt, a workbook import's opening stock). It builds; the caller persists.
package receiving

import (
	"fmt"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// The note codes of an import's opening stock and manufacture date (the shared ones are
// completeness'): why a value was dropped or changed.
const (
	// NoteInFuture: the manufacture date is after the company's business day.
	NoteInFuture = "in_future"
	// NoteNegativeStockZeroed: a negative opening stock was taken as none.
	NoteNegativeStockZeroed = "negative_stock_zeroed"
	// NoteExpiredNoStock: the batch is past its printed expiry, so its opening stock was not taken in.
	NoteExpiredNoStock = "expired_no_stock"
)

// ErrInvalid is a receipt the rule cannot judge: a negative quantity under [product.Strict] (a hand-made
// receipt states what it takes in; only an import is lenient with a negative opening stock), or stock
// to take in with no ledger row id.
var ErrInvalid = errs.New(errs.KindInvalidInput, "receiving", "invalid receipt")

// FieldOpeningStock names the opening stock in a note.
const FieldOpeningStock = "opening_stock"

// Receive builds a new batch from spec and, when qty is positive, applies the inbound and returns its
// ledger row (nil otherwise); it writes nothing, so a refusal leaves the database untouched.
//
//   - [product.Strict] (a batch added by hand, a goods receipt) refuses: a manufacture date after the
//     company business day ([batch.ErrManufactureDateInFuture]), an invalid spec ([batch.ErrInvalid]),
//     a batch past its printed expiry ([batch.ErrExpired]) and a bad quantity ([batch.ErrInvalid]).
//   - [product.Lenient] (an import) lands the batch and notes what it could not take: a manufacture
//     date in the future is dropped, a negative opening stock is taken as none, and a batch past its
//     printed expiry takes no stock. The batch is built incomplete when a printed fact is missing.
func Receive(spec batch.ReceiptSpec, qty int64, w batch.SaleWindow, m product.Mode) (*batch.Batch, *stockmovement.Movement, []completeness.Note, error) {
	var notes []completeness.Note
	printed := spec.Printed
	if m == product.Strict {
		if err := CheckPrinted(batch.Spec{
			BatchNumber: printed.BatchNumber, ManufactureDate: printed.ManufactureDate, ExpiryDate: printed.ExpiryDate,
			ManufacturerName: printed.ManufacturerName, ManufacturingLicenceNumber: printed.ManufacturingLicenceNumber,
			MRPPaise: amount(printed.MRPPaise), PurchasePricePaise: amount(printed.PurchasePricePaise),
		}, w); err != nil {
			return nil, nil, nil, err
		}
	} else if w.ManufactureDateInFuture(printed.ManufactureDate) {
		notes = append(notes, completeness.DroppedNote(batch.FieldManufactureDate, NoteInFuture, printed.ManufactureDate.Format(time.DateOnly)))
		printed.ManufactureDate = time.Time{}
	}
	b, err := build(spec, printed, m)
	if err != nil {
		return nil, nil, nil, err
	}
	original := strconv.FormatInt(qty, 10)
	switch {
	case qty < 0 && m == product.Strict:
		return nil, nil, nil, fmt.Errorf("%w: quantity must be >= 0 (got %d)", ErrInvalid, qty)
	case qty > 0 && spec.MovementID == "":
		return nil, nil, nil, fmt.Errorf("%w: movement id required to take stock in", ErrInvalid)
	case qty == 0:
		return b, nil, notes, nil
	case m == product.Lenient && qty < 0:
		return b, nil, append(notes, completeness.DroppedNote(FieldOpeningStock, NoteNegativeStockZeroed, original)), nil
	case m == product.Lenient && b.IsPastPrintedExpiry(w.Today):
		return b, nil, append(notes, completeness.DroppedNote(FieldOpeningStock, NoteExpiredNoStock, original)), nil
	}
	if err := b.ApplyMovement(batch.MovementInbound, qty, spec.At, w.Today); err != nil {
		return nil, nil, nil, fmt.Errorf("opening stock: %w", err)
	}
	mv, err := NewInboundMovement(b, spec, qty, m)
	if err != nil {
		return nil, nil, nil, err
	}
	return b, mv, notes, nil
}

// CheckPrinted is the rule the printed facts of a new batch must meet under [product.Strict]: the
// manufacture date not after the company business day, and a spec [batch.CheckSpec] accepts. [Receive]
// applies it, and so does the receipt judge ([JudgeLine]), so the judge and the write cannot drift. Whether
// the batch may take stock in (its printed expiry) is [batch.SaleWindow.CheckInbound], judged apart because a
// receipt of no units never asks it.
func CheckPrinted(s batch.Spec, w batch.SaleWindow) error {
	if err := w.CheckManufactureDate(s.ManufactureDate); err != nil {
		return err
	}
	if err := batch.CheckSpec(s); err != nil {
		return fmt.Errorf("construct batch: %w", err)
	}
	return nil
}

// NewInboundMovement is the inbound ledger row of qty units on b, after the movement was applied to b: it
// carries the quantity on hand after it. spec names the row (its id, words, author and instant): a new
// batch's [batch.ReceiptSpec], or just those members for stock received into a batch that exists.
// Strict records the row's domain event; lenient (an import) records none, the chunk's event states it.
func NewInboundMovement(b *batch.Batch, spec batch.ReceiptSpec, qty int64, m product.Mode) (*stockmovement.Movement, error) {
	ms := stockmovement.Spec{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: b.TenantID(), Type: batch.MovementInbound,
		Quantity: qty, QuantityOnHandAfter: b.QuantityOnHand(), Reason: spec.Reason,
		ActorMembershipID: spec.Actor, SourceReference: spec.SourceReference,
	}
	id := stockmovement.ID(spec.MovementID)
	var (
		mv  *stockmovement.Movement
		err error
	)
	if m == product.Lenient {
		mv, err = stockmovement.NewImported(id, ms, spec.Operator, spec.At)
	} else {
		mv, err = stockmovement.New(id, ms, spec.At)
	}
	if err != nil {
		return nil, fmt.Errorf("construct inbound movement: %w", err)
	}
	return mv, nil
}

// build is the batch of spec: [batch.New] strict, [batch.NewImported] lenient.
func build(spec batch.ReceiptSpec, printed batch.ImportSpec, m product.Mode) (*batch.Batch, error) {
	if m == product.Lenient {
		b, err := batch.NewImported(spec.BatchID, spec.ProductID, spec.TenantID, spec.Actor, spec.Operator, spec.Origin, printed, spec.At)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	b, err := batch.New(spec.BatchID, spec.ProductID, spec.TenantID, spec.Actor, batch.Spec{
		BatchNumber: printed.BatchNumber, ManufactureDate: printed.ManufactureDate, ExpiryDate: printed.ExpiryDate,
		ManufacturerName: printed.ManufacturerName, ManufacturingLicenceNumber: printed.ManufacturingLicenceNumber,
		MRPPaise: amount(printed.MRPPaise), PurchasePricePaise: amount(printed.PurchasePricePaise),
	}, spec.At)
	if err != nil {
		return nil, fmt.Errorf("construct batch: %w", err)
	}
	return b, nil
}

func amount(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
