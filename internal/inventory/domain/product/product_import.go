package product

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/hsncode"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The field codes of the product gaps, in the order [Product.MissingFields] lists them.
const (
	FieldDosageForm   = "dosage_form"
	FieldPackSize     = "pack_size"
	FieldHSNCode      = "hsn_code"
	FieldGSTRate      = "gst_rate"
	FieldDrugSchedule = "drug_schedule"
)

// GapFields is every field a product may miss, in the order [Product.MissingFields] lists them.
func GapFields() []string {
	return []string{FieldDosageForm, FieldPackSize, FieldHSNCode, FieldGSTRate, FieldDrugSchedule}
}

// The codes of a [completeness.Note] an import drops a value with.
const (
	NoteInvalid           = "invalid"
	NoteTooLong           = "too_long"
	NoteInvalidCharacters = "invalid_characters"
)

// ErrAlreadySet is a fill of a field the record already has: a fill sets a missing field, it
// never changes or clears one (fill-only fields keep today's immutability).
var ErrAlreadySet = errs.New(errs.KindConflict, "product", "field already set")

// AlreadySetError names the fields a fill found already set; it matches [ErrAlreadySet].
type AlreadySetError struct{ Fields []string }

func (e *AlreadySetError) Error() string {
	return ErrAlreadySet.Error() + ": " + strings.Join(e.Fields, ", ")
}

// Unwrap makes errors.Is(err, ErrAlreadySet) and the error's kind match.
func (e *AlreadySetError) Unwrap() error { return ErrAlreadySet }

// ImportSpec is one product row of a workbook import, as the import handler read it. Only SKU
// and Name are required; every other field may be empty (missing).
type ImportSpec struct {
	SKU, Name, DosageForm, PackSize, HSNCode string
	// GSTRateID is the company rate list entry the row's GST % matched; "" = no rate, and then
	// GSTRateBps must be 0. GSTRateBps is that entry's rate.
	GSTRateID  string
	GSTRateBps int
	// OwnBrand is nil when the source does not say.
	OwnBrand                                                        *bool
	Active                                                          bool
	ProductCategory, Manufacturer, Composition, DrugScheduleClassID string
	DefaultSaleRatePaise                                            int64
}

// NormaliseImport drops each invalid optional value of spec, noting it, and trims the ones it
// keeps; the row is then created incomplete. It judges with the domain's own rules (hsncode,
// textlimit, the GST slabs), so a normalised spec is refused by [NewImported] only for its required
// fields (SKU and Name, which it leaves as they are).
func NormaliseImport(spec ImportSpec) (ImportSpec, []completeness.Note) {
	var notes []completeness.Note
	drop := func(field, code, original string) {
		notes = append(notes, completeness.Note{Field: field, Code: code, Original: original})
	}
	text := func(field string, v *string, maxChars int) {
		t := strings.TrimSpace(*v)
		if err := textlimit.Chars(field, t, maxChars); err != nil {
			drop(field, textNoteCode(err), *v)
			t = ""
		}
		*v = t
	}
	text(FieldDosageForm, &spec.DosageForm, DosageFormMaxLength)
	text(FieldPackSize, &spec.PackSize, PackSizeMaxLength)
	if h := strings.TrimSpace(spec.HSNCode); h != "" {
		code, err := hsncode.New(h)
		if err != nil {
			drop(FieldHSNCode, NoteInvalid, spec.HSNCode)
		}
		spec.HSNCode = code.String()
	} else {
		spec.HSNCode = ""
	}
	spec.GSTRateID = strings.TrimSpace(spec.GSTRateID)
	switch {
	case spec.GSTRateID == "":
		spec.GSTRateBps = 0
	case !isUUID(spec.GSTRateID):
		drop(FieldGSTRate, NoteInvalid, spec.GSTRateID)
		spec.GSTRateID, spec.GSTRateBps = "", 0
	case !commercepolicy.IsGSTSlab(spec.GSTRateBps):
		drop(FieldGSTRate, NoteInvalid, strconv.Itoa(spec.GSTRateBps))
		spec.GSTRateID, spec.GSTRateBps = "", 0
	}
	text("product_category", &spec.ProductCategory, ProductCategoryMaxLength)
	text("manufacturer", &spec.Manufacturer, ManufacturerMaxLen)
	text("composition", &spec.Composition, CompositionMaxLen)
	if c := strings.TrimSpace(spec.DrugScheduleClassID); c != "" && !isUUID(c) {
		drop(FieldDrugSchedule, NoteInvalid, spec.DrugScheduleClassID)
		spec.DrugScheduleClassID = ""
	} else {
		spec.DrugScheduleClassID = c
	}
	if spec.DefaultSaleRatePaise < 0 || spec.DefaultSaleRatePaise > DefaultSaleRateMaxPaise {
		drop("default_sale_rate_paise", NoteInvalid, strconv.FormatInt(spec.DefaultSaleRatePaise, 10))
		spec.DefaultSaleRatePaise = 0
	}
	return spec, notes
}

// textNoteCode is the note code of a textlimit refusal.
func textNoteCode(err error) string {
	if errors.Is(err, textlimit.ErrInvalidCharacters) {
		return NoteInvalidCharacters
	}
	return NoteTooLong
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// CheckImportAuthor is the one rule of who imported a record (ADR 0080, preflight H1): a member of
// the company (actor) or LeadKart staff inside operator scope (operator, whose membership is
// another company's), exactly one of the two. Returns [ErrInvalid] (wrapped) otherwise.
func CheckImportAuthor(actor membership.ID, operator uuid.UUID) error {
	switch {
	case actor.IsZero() == (operator == uuid.Nil):
		return fmt.Errorf("%w: exactly one of actor and operator imports the record", ErrInvalid)
	case !actor.IsZero():
		return validateUUID("actorID", actor.String())
	}
	return nil
}

// NewImported constructs a product a workbook import created: SKU and Name are required, every
// catalogue field may be missing ([Product.MissingFields] names them), the product starts
// active or inactive as the row says, with the default alert threshold. A value that is
// present must be valid ([NormaliseImport] drops the invalid ones first). It records no domain
// event: the import emits one integration event per committed chunk, never one per product (as
// membership.NewImported). actor and operator are its author ([CheckImportAuthor]). Returns
// [ErrInvalid] (wrapped) on violation.
func NewImported(id ID, tenantID tenant.ID, actor membership.ID, operator uuid.UUID, spec ImportSpec, now time.Time) (*Product, error) {
	for _, f := range []struct{ name, val string }{{"id", id.String()}, {"tenantID", tenantID.String()}} {
		if err := validateUUID(f.name, f.val); err != nil {
			return nil, err
		}
	}
	if err := CheckImportAuthor(actor, operator); err != nil {
		return nil, err
	}
	sku, err := validateSKU(spec.SKU)
	if err != nil {
		return nil, err
	}
	name, err := validateBoundedTrim(spec.Name, "name", NameMinLength, NameMaxLength)
	if err != nil {
		return nil, err
	}
	var texts [5]string
	for i, f := range []struct {
		field, in string
		maxChars  int
	}{
		{FieldDosageForm, spec.DosageForm, DosageFormMaxLength},
		{FieldPackSize, spec.PackSize, PackSizeMaxLength},
		{"manufacturer", spec.Manufacturer, ManufacturerMaxLen},
		{"product_category", spec.ProductCategory, ProductCategoryMaxLength},
		{FieldHSNCode, spec.HSNCode, HSNCodeMaxLength},
	} {
		texts[i] = strings.TrimSpace(f.in)
		if err := textlimit.Chars(f.field, texts[i], f.maxChars); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	dosage, packSize, manufacturer, category, hsn := texts[0], texts[1], texts[2], texts[3], texts[4]
	if hsn != "" {
		code, err := hsncode.New(hsn)
		if err != nil {
			return nil, fmt.Errorf("%w: hsn_code: %w", ErrInvalid, err)
		}
		hsn = code.String()
	}
	hasRate := strings.TrimSpace(spec.GSTRateID) != ""
	if hasRate {
		if err := checkGSTRate(spec.GSTRateBps); err != nil {
			return nil, err
		}
	} else if spec.GSTRateBps != 0 {
		return nil, fmt.Errorf("%w: gst_rate_bps %d without a gst_rate_id", ErrInvalid, spec.GSTRateBps)
	}
	if category == "" {
		category = ProductCategoryDefault
	}
	extra, err := validateCatalogue(Spec{
		GSTRateID: spec.GSTRateID, DefaultSaleRatePaise: spec.DefaultSaleRatePaise,
		Composition: spec.Composition, DrugScheduleClassID: spec.DrugScheduleClassID,
	})
	if err != nil {
		return nil, err
	}
	var ownBrand *bool
	if spec.OwnBrand != nil {
		v := *spec.OwnBrand
		ownBrand = &v
	}
	now = now.UTC()
	return &Product{
		id: id, tenantID: tenantID, sku: sku, name: name,
		dosageForm: dosage, packSize: packSize, hsnCode: hsn,
		gstRateBps: spec.GSTRateBps, hasGSTRate: hasRate, gstRateID: extra.gstRateID,
		manufacturer: manufacturer, isActive: spec.Active, ownBrand: ownBrand,
		expiryAlertThresholdDays: ExpiryAlertThresholdDaysDefault, productCategory: category,
		defaultSaleRatePaise: spec.DefaultSaleRatePaise, composition: extra.composition,
		drugScheduleClassID: extra.drugScheduleClassID,
		createdBy:           actor, operatorPersonID: operator,
		createdAt: now, updatedAt: now,
	}, nil
}

// Presence is what a product's gaps are judged on: its optional catalogue fields. A read model
// that holds the row (not the aggregate) judges its gaps with it, by the one rule.
type Presence struct {
	DosageForm, PackSize, HSNCode string
	HasGSTRate                    bool
	DrugScheduleClassID           string
}

// MissingFields is the gaps of the product, in [GapFields] order. A missing drug schedule is a
// gap only when the company's schedule mode is required (scheduleRequired).
func (s Presence) MissingFields(scheduleRequired bool) []completeness.Gap {
	var gaps []completeness.Gap
	for _, f := range []struct {
		field   string
		missing bool
	}{
		{FieldDosageForm, s.DosageForm == ""},
		{FieldPackSize, s.PackSize == ""},
		{FieldHSNCode, s.HSNCode == ""},
		{FieldGSTRate, !s.HasGSTRate},
		{FieldDrugSchedule, scheduleRequired && s.DrugScheduleClassID == ""},
	} {
		if f.missing {
			gaps = append(gaps, completeness.GapOf(completeness.KindProduct, f.field))
		}
	}
	return gaps
}

// MissingFields is the product's gaps (computed, never stored), each with what it blocks.
func (p *Product) MissingFields(scheduleRequired bool) []completeness.Gap {
	return Presence{
		DosageForm: p.dosageForm, PackSize: p.packSize, HSNCode: p.hsnCode,
		HasGSTRate: p.hasGSTRate, DrugScheduleClassID: p.drugScheduleClassID,
	}.MissingFields(scheduleRequired)
}

// ProductFill sets missing catalogue fields; nil leaves a field alone.
type ProductFill struct {
	DosageForm, PackSize, HSNCode *string
}

// Fill sets the given fields the product misses. A field it already has is [ErrAlreadySet]
// (an [*AlreadySetError] naming every such field) unless the value is the same; a fill never
// clears (an empty value is [ErrInvalid]). Every value is checked before any is set, so a
// refused fill changes nothing. A fill that sets a field records an UpdatedEvent naming the
// filled fields, by actorID; the same values again change nothing and record nothing.
func (p *Product) Fill(actorID membership.ID, f ProductFill, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	steps := []struct {
		field string
		in    *string
		cur   *string
		check func(string) (string, error)
	}{
		{FieldDosageForm, f.DosageForm, &p.dosageForm, func(v string) (string, error) {
			return validateBoundedTrim(v, FieldDosageForm, DosageFormMinLength, DosageFormMaxLength)
		}},
		{FieldPackSize, f.PackSize, &p.packSize, func(v string) (string, error) {
			return validateBoundedTrim(v, FieldPackSize, PackSizeMinLength, PackSizeMaxLength)
		}},
		{FieldHSNCode, f.HSNCode, &p.hsnCode, func(v string) (string, error) {
			code, err := hsncode.New(v)
			if err != nil {
				return "", fmt.Errorf("%w: hsn_code: %w", ErrInvalid, err)
			}
			return code.String(), nil
		}},
	}
	next := make([]string, len(steps))
	var already []string
	for i, s := range steps {
		if s.in == nil {
			continue
		}
		v, err := s.check(*s.in)
		if err != nil {
			return err
		}
		if *s.cur != "" {
			if *s.cur != v {
				already = append(already, s.field)
			}
			continue
		}
		next[i] = v
	}
	if len(already) > 0 {
		return &AlreadySetError{Fields: already}
	}
	var filled []string
	for i, s := range steps {
		if next[i] != "" {
			*s.cur = next[i]
			filled = append(filled, s.field)
		}
	}
	if len(filled) > 0 {
		p.updatedAt = now.UTC()
		p.recordEvent(UpdatedEvent{ProductID: p.id, TenantID: p.tenantID, ActorID: actorID, ChangedFields: filled, At: p.updatedAt})
	}
	return nil
}
