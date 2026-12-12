package receiving

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// WarningPastSellableCutoff is returned (never an error) when stock is received into a batch whose expiry is
// already inside the company's stop-selling window: the stock is on hand but cannot be sold.
const WarningPastSellableCutoff = "past_sellable_cutoff"

// ErrBatchMismatch is returned when goods arrive under a batch number the product already has, but
// with another printed expiry or MRP: the manufacturer's batch number names one batch, so the two
// cannot both be right and the receipt is refused rather than merged.
var ErrBatchMismatch = errors.New("inventory: the batch exists with another expiry or MRP")

// MakerError refuses the printed maker of a NEW batch from a goods receipt. Field is the batch member
// (manufacturer_name or manufacturing_licence_number); Code is the humantext wire code: required (the
// name when neither the receipt nor the product names one, the licence: it has no default), too_long
// (over the batch column) or invalid_characters. An existing batch keeps its maker and needs neither.
type MakerError struct{ Field, Code string }

func (e *MakerError) Error() string {
	return "inventory: the new batch's " + e.Field + ": " + e.Code
}

// ReceiptLine is one product line of a goods receipt as the carton prints it: the quantity (accepted plus
// free units; rejected units never come in) goes into the batch the manufacturer's batch number names.
type ReceiptLine struct {
	LineNo      int
	ProductID   product.ID
	BatchNumber string
	// The maker (name and manufacturing licence) is read only for a new batch; an empty name falls back
	// to the product's manufacturer.
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	// LandedRatePaise is the cost of one unit with the free units counted (rate × qty / (qty + free)).
	LandedRatePaise int64
	Quantity        int64
}

// ExistingBatch is what the receipt's batch number already names.
type ExistingBatch struct {
	ExpiryDate time.Time
	MRPPaise   int64
	// HasMRP is false for an imported batch that waits for its MRP.
	HasMRP bool
}

// LineFacts is what a line is judged against: the product's standing and the batch the number names,
// if any.
type LineFacts struct {
	ProductFound        bool
	ProductActive       bool
	ProductManufacturer string
	// Batch is nil when the batch number is new for the product.
	Batch *ExistingBatch
}

// JudgeLine is the ONE rule of a goods receipt line: the receipt step and the receipt judge call it, so a
// line is refused for the same reason by both. It writes nothing.
//
// Refusals: product.ErrNotFound, product.ErrInactive; for an existing batch [ErrBatchMismatch] (another
// expiry or MRP, or a batch still waiting for its MRP) and batch.ErrExpired; for a new batch what
// [Receive] refuses (batch.ErrManufactureDateInFuture, batch.ErrInvalid, batch.ErrExpired) and a
// [*MakerError]. The warnings are non-fatal ([WarningPastSellableCutoff]).
func JudgeLine(facts LineFacts, line ReceiptLine, w batch.SaleWindow) ([]string, error) {
	if line.Quantity <= 0 {
		return nil, fmt.Errorf("%w: quantity must be > 0 (got %d)", batch.ErrInvalid, line.Quantity)
	}
	if !facts.ProductFound {
		return nil, product.ErrNotFound
	}
	if !facts.ProductActive {
		return nil, product.ErrInactive
	}
	if facts.Batch != nil {
		return judgeExisting(*facts.Batch, line, w)
	}
	return judgeNew(facts, line, w)
}

func judgeExisting(b ExistingBatch, line ReceiptLine, w batch.SaleWindow) ([]string, error) {
	// A batch missing its expiry or MRP (an imported batch) is not the receipt's batch either: the
	// printed facts are filled on the batch first (PATCH /inventory/batches/{id}), never guessed here.
	if !b.ExpiryDate.Equal(line.ExpiryDate.UTC()) || !b.HasMRP || b.MRPPaise != line.MRPPaise {
		return nil, fmt.Errorf("%w: batch %s", ErrBatchMismatch, line.BatchNumber)
	}
	if err := w.CheckInbound(b.ExpiryDate); err != nil {
		return nil, fmt.Errorf("batch %s: %w", line.BatchNumber, err)
	}
	return sellableWarnings(w, b.ExpiryDate), nil
}

// judgeNew judges a batch the line would make, with the primitives [Receive] builds it from and writes
// nothing: no batch is built, so no id is needed. A manufacture date after the business day, a spec
// [batch.CheckSpec] refuses, a printed expiry that is over.
func judgeNew(facts LineFacts, line ReceiptLine, w batch.SaleWindow) ([]string, error) {
	maker, licence, err := PrintedMaker(facts.ProductManufacturer, line.ManufacturerName, line.ManufacturingLicenceNumber)
	if err != nil {
		return nil, err
	}
	if err := w.CheckManufactureDate(line.ManufactureDate); err != nil {
		return nil, err
	}
	if err := batch.CheckSpec(batch.Spec{
		BatchNumber: line.BatchNumber, ManufactureDate: line.ManufactureDate, ExpiryDate: line.ExpiryDate,
		ManufacturerName: maker, ManufacturingLicenceNumber: licence,
		MRPPaise: line.MRPPaise, PurchasePricePaise: line.LandedRatePaise,
	}); err != nil {
		return nil, fmt.Errorf("construct batch: %w", err)
	}
	if err := w.CheckInbound(line.ExpiryDate); err != nil {
		return nil, err
	}
	return sellableWarnings(w, line.ExpiryDate), nil
}

// FactsOf is what a line is judged against, read off the product and the batch its number names: the
// ONE place the facts are built, for the receipt step and the receipt judge alike. A nil product is a
// product that is not the company's; a nil batch, a batch number new to the product.
func FactsOf(p *product.Product, b *batch.Batch) LineFacts {
	if p == nil {
		return LineFacts{}
	}
	facts := LineFacts{ProductFound: true, ProductActive: p.IsActive(), ProductManufacturer: p.Manufacturer()}
	if b != nil {
		mrp, hasMRP := b.MRPPaise()
		facts.Batch = &ExistingBatch{ExpiryDate: b.ExpiryDate(), MRPPaise: mrp, HasMRP: hasMRP}
	}
	return facts
}

func sellableWarnings(w batch.SaleWindow, expiryDate time.Time) []string {
	if w.IsSellable(expiryDate) {
		return nil
	}
	return []string{WarningPastSellableCutoff}
}

// PrintedMaker answers the maker a new batch carries: the receipt's, the name falling back to the
// product's manufacturer. A missing or over-long one is a [*MakerError], never a guess or a bare
// invalid_batch.
func PrintedMaker(productManufacturer, name, licence string) (maker, licenceNumber string, err error) {
	name, licence = strings.TrimSpace(name), strings.TrimSpace(licence)
	if name == "" {
		name = productManufacturer
	}
	if err := makerMember("manufacturer_name", name, batch.ManufacturerNameMaxLen); err != nil {
		return "", "", err
	}
	if err := makerMember("manufacturing_licence_number", licence, batch.ManufacturingLicenceMax); err != nil {
		return "", "", err
	}
	return name, licence, nil
}

// makerMember checks one member of the printed maker by the batch column's rule (textlimit.Chars).
func makerMember(field, v string, maxChars int) error {
	switch err := textlimit.Chars(field, v, maxChars); {
	case v == "":
		return &MakerError{Field: field, Code: humantext.CodeRequired}
	case errors.Is(err, textlimit.ErrInvalidCharacters):
		return &MakerError{Field: field, Code: humantext.Code}
	case err != nil:
		return &MakerError{Field: field, Code: humantext.CodeTooLong}
	}
	return nil
}

// Refusal names a judged line's refusal by its wire code, with the printed field a maker refusal names.
// ok is false for anything else (a fault, or batch.ErrBatchNumberTaken: a batch made at the same moment
// is retried, never refused).
func Refusal(err error) (code stockrequest.Reason, field, fieldCode string, ok bool) {
	if mk, isMaker := errors.AsType[*MakerError](err); isMaker {
		return stockrequest.ReasonInvalidBatch, mk.Field, mk.Code, true
	}
	switch {
	case errors.Is(err, product.ErrNotFound):
		return stockrequest.ReasonProductNotFound, "", "", true
	case errors.Is(err, product.ErrInactive):
		return stockrequest.ReasonProductInactive, "", "", true
	case errors.Is(err, ErrBatchMismatch):
		return stockrequest.ReasonBatchMismatch, "", "", true
	case errors.Is(err, batch.ErrExpired):
		return stockrequest.ReasonBatchExpired, "", "", true
	case errors.Is(err, batch.ErrManufactureDateInFuture), errors.Is(err, batch.ErrInvalid), errors.Is(err, ErrInvalid):
		return stockrequest.ReasonInvalidBatch, "", "", true
	}
	return "", "", "", false
}

// Verdict is the judgement of one line of a receipt: accepted (Err nil, Warnings), or refused with Code and,
// for a maker refusal, the printed Field and its FieldCode. Err is kept as judged: a refusal this rule does
// not name has no Code and is a fault, never an answer.
type Verdict struct {
	LineNo    int
	Warnings  []string
	Code      stockrequest.Reason
	Field     string
	FieldCode string
	Err       error
}

// JudgeLines judges every line of one receipt, in line order, and writes nothing. facts[i] is what lines[i] is
// judged against. A batch number new to the product that an earlier line of the receipt already names is
// judged as the batch that line makes: its expiry and MRP, as the receipt writes the earlier line first.
func JudgeLines(facts []LineFacts, lines []ReceiptLine, w batch.SaleWindow) []Verdict {
	out := make([]Verdict, 0, len(lines))
	made := map[string]ExistingBatch{}
	for i, l := range lines {
		f := facts[i]
		key := string(l.ProductID) + "\x00" + l.BatchNumber
		if earlier, ok := made[key]; ok && f.Batch == nil {
			f.Batch = &earlier
		}
		warnings, err := JudgeLine(f, l, w)
		v := Verdict{LineNo: l.LineNo, Warnings: warnings, Err: err}
		if err == nil && f.Batch == nil {
			made[key] = ExistingBatch{ExpiryDate: l.ExpiryDate.UTC(), MRPPaise: l.MRPPaise, HasMRP: true}
		}
		if err != nil {
			v.Code, v.Field, v.FieldCode, _ = Refusal(err)
		}
		out = append(out, v)
	}
	return out
}
