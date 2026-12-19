package product

import (
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// ErrNothingToCorrect is a correction that names no change.
var ErrNothingToCorrect = errs.New(errs.KindInvalidInput, "product", "nothing to correct")

// Correction names the identity fields of a product typed wrong; nil leaves a field as it is.
type Correction struct {
	HSNCode    *string
	PackSize   *string
	DosageForm *string
}

// Correct changes a product's HSN code, pack size and dosage form, with a reason. A blank field is
// filled ([Product.Fill]), not corrected: naming one is [completeness.ErrNotSet]. The values meet the
// rules [New] applies. Only fields that differ change; none differing is [ErrNothingToCorrect].
// Records [CorrectedEvent].
func (p *Product) Correct(actorID membership.ID, c Correction, reason string, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	reason, err := textlimit.CorrectionReason(reason)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if unset := p.unsetFields(c); len(unset) > 0 {
		return &completeness.NotSetError{Kind: completeness.KindProduct, Fields: unset}
	}
	next := *p
	changed, err := c.apply(&next)
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		return ErrNothingToCorrect
	}
	slices.Sort(changed)
	next.updatedAt = now.UTC()
	*p = next
	p.recordEvent(CorrectedEvent{
		ProductID: p.id, TenantID: p.tenantID, ActorID: actorID,
		ChangedFields: changed, Reason: reason, At: p.updatedAt,
	})
	return nil
}

// apply writes the corrected values onto p, a copy of the product, and names the ones that differ.
func (c Correction) apply(p *Product) ([]string, error) {
	var changed []string
	set := func(field string, dst *string, v string) {
		if *dst != v {
			*dst = v
			changed = append(changed, field)
		}
	}
	if c.DosageForm != nil {
		v, err := validateBoundedTrim(*c.DosageForm, "dosage_form", DosageFormMinLength, DosageFormMaxLength)
		if err != nil {
			return nil, err
		}
		set("dosage_form", &p.dosageForm, v)
	}
	if c.PackSize != nil {
		v, err := validateBoundedTrim(*c.PackSize, "pack_size", PackSizeMinLength, PackSizeMaxLength)
		if err != nil {
			return nil, err
		}
		set("pack_size", &p.packSize, v)
	}
	if c.HSNCode != nil {
		v, err := NewHSN(*c.HSNCode)
		if err != nil {
			return nil, fmt.Errorf("%w: hsn_code: %w", ErrInvalid, err)
		}
		set("hsn_code", &p.hsnCode, string(v))
	}
	return changed, nil
}

// unsetFields names the fields c changes that the product does not have yet.
func (p *Product) unsetFields(c Correction) []string {
	var unset []string
	for _, f := range []struct {
		field        string
		named, blank bool
	}{
		{FieldDosageForm, c.DosageForm != nil, p.dosageForm == ""},
		{FieldPackSize, c.PackSize != nil, p.packSize == ""},
		{FieldHSNCode, c.HSNCode != nil, p.hsnCode == ""},
	} {
		if f.named && f.blank {
			unset = append(unset, f.field)
		}
	}
	return unset
}
