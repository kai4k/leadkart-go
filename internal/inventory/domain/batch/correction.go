package batch

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// ErrCommitted — the batch has been reserved, sold or returned to its maker, so its printed details
// are on a document and are not edited any more.
var ErrCommitted = errs.New(errs.KindConflict, "batch", "batch is committed; its printed details cannot be corrected")

// ErrNothingToCorrect — a correction that names no field, or only the values already there.
var ErrNothingToCorrect = errs.New(errs.KindInvalidInput, "batch", "nothing to correct")

// Correction names the printed fields to change; a nil field is left as it is. None can be cleared.
type Correction struct {
	BatchNumber                *string
	ManufactureDate            *time.Time
	ExpiryDate                 *time.Time
	MRPPaise                   *int64
	ManufacturerName           *string
	ManufacturingLicenceNumber *string
}

// CommittedAt is when the batch was first reserved, sold or returned to its maker; the zero time
// while it has not been.
func (b *Batch) CommittedAt() time.Time { return b.committedAt }

// commitOn commits the batch at its first movement that puts its printed details on a document.
func (b *Batch) commitOn(movement MovementType, now time.Time) {
	if (sells(movement) || movement == MovementReturnToMaker) && b.committedAt.IsZero() {
		b.committedAt = now.UTC()
	}
}

// Correct changes printed details typed wrong, while the batch is not committed ([ErrCommitted]).
// A blank field is filled ([Batch.Fill]), not corrected: naming one is [completeness.ErrNotSet].
// The values meet the rules [New] applies. Only fields that differ change; none differing is
// [ErrNothingToCorrect]. Records [CorrectedEvent].
func (b *Batch) Correct(actorID membership.ID, c Correction, reason string, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	if !b.committedAt.IsZero() {
		return fmt.Errorf("%w: batch %s", ErrCommitted, b.id)
	}
	reason, err := textlimit.CorrectionReason(reason)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if unset := b.unsetFields(c); len(unset) > 0 {
		return &completeness.NotSetError{Kind: completeness.KindBatch, Fields: unset}
	}
	next := *b
	changed, err := c.applyDates(&next)
	if err != nil {
		return err
	}
	texts, err := c.applyTexts(&next)
	if err != nil {
		return err
	}
	changed = append(changed, texts...)
	if m := c.MRPPaise; m != nil {
		if *m < 0 {
			return fmt.Errorf("%w: mrp_paise must be >= 0 (got %d)", ErrInvalid, *m)
		}
		if b.mrpPaise != *m {
			next.mrpPaise = *m
			changed = append(changed, FieldMRP)
		}
	}
	if len(changed) == 0 {
		return ErrNothingToCorrect
	}
	slices.Sort(changed)
	next.version++
	next.updatedAt = now.UTC()
	*b = next
	b.recordEvent(CorrectedEvent{
		BatchID: b.id, ProductID: b.productID, TenantID: b.tenantID, ActorID: actorID,
		ChangedFields: changed, Reason: reason, At: b.updatedAt,
	})
	return nil
}

// applyDates writes the corrected dates onto b, a copy of the batch, and names the ones that differ.
func (c Correction) applyDates(b *Batch) ([]string, error) {
	var changed []string
	if c.ExpiryDate != nil {
		e := utcOrZero(*c.ExpiryDate)
		if e.IsZero() || !expiry.IsMonthEnd(e) {
			return nil, fmt.Errorf("%w: expiry_date must be the last day of the printed month", ErrInvalid)
		}
		if !b.expiryDate.Equal(e) {
			b.expiryDate = e
			changed = append(changed, FieldExpiryDate)
		}
	}
	if c.ManufactureDate != nil {
		m := utcOrZero(*c.ManufactureDate)
		if m.IsZero() {
			return nil, fmt.Errorf("%w: manufacture_date required", ErrInvalid)
		}
		if !b.manufactureDate.Equal(m) {
			b.manufactureDate = m
			changed = append(changed, FieldManufactureDate)
		}
	}
	return changed, checkDates(b.manufactureDate, b.expiryDate)
}

// applyTexts writes the corrected texts onto b, a copy of the batch, and names the ones that differ.
func (c Correction) applyTexts(b *Batch) ([]string, error) {
	var changed []string
	for _, t := range []struct {
		field    string
		in       *string
		dst      *string
		maxChars int
	}{
		{FieldBatchNumber, c.BatchNumber, &b.batchNumber, BatchNumberMaxLen},
		{FieldManufacturerName, c.ManufacturerName, &b.manufacturerName, ManufacturerNameMaxLen},
		{FieldManufacturingLicenceNumber, c.ManufacturingLicenceNumber, &b.manufacturingLicenceNumber, ManufacturingLicenceMax},
	} {
		if t.in == nil {
			continue
		}
		v := strings.TrimSpace(*t.in)
		if v == "" {
			return nil, fmt.Errorf("%w: %s required", ErrInvalid, t.field)
		}
		if err := textlimit.Chars(t.field, v, t.maxChars); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if *t.dst == v {
			continue
		}
		*t.dst = v
		changed = append(changed, t.field)
		if t.field == FieldManufacturerName {
			b.pendingMakerKey = "" // a person named the maker, as [Batch.Fill] does
		}
	}
	return changed, nil
}

// unsetFields names the fields c changes that the batch does not have yet.
func (b *Batch) unsetFields(c Correction) []string {
	var unset []string
	for _, f := range []struct {
		field        string
		named, blank bool
	}{
		{FieldBatchNumber, c.BatchNumber != nil, b.batchNumber == ""},
		{FieldManufactureDate, c.ManufactureDate != nil, b.manufactureDate.IsZero()},
		{FieldExpiryDate, c.ExpiryDate != nil, b.expiryDate.IsZero()},
		{FieldMRP, c.MRPPaise != nil, !b.hasMRP},
		{FieldManufacturerName, c.ManufacturerName != nil, b.manufacturerName == ""},
		{FieldManufacturingLicenceNumber, c.ManufacturingLicenceNumber != nil, b.manufacturingLicenceNumber == ""},
	} {
		if f.named && f.blank {
			unset = append(unset, f.field)
		}
	}
	return unset
}
