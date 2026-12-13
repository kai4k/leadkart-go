package product

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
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
	// PendingMakerKey is the source key of the supplier the row named as its maker when that supplier had not
	// landed (a held supplier row): [Product.LinkMaker] links it when it does. "" when the maker linked or none was named.
	PendingMakerKey string
}

// NormaliseImport drops each invalid optional value of spec, noting it, and trims the ones it
// keeps; the row is then created incomplete. It judges with the domain's own rules (hsn.go,
// textlimit, the GST slabs), so a normalised spec is refused by [NewImported] only for its required
// fields (SKU and Name, which it leaves as they are).
func NormaliseImport(spec ImportSpec) (ImportSpec, []completeness.Note) {
	var notes []completeness.Note
	drop := func(field, code, original string) {
		notes = append(notes, completeness.DroppedNote(field, code, original))
	}
	text := func(field string, v *string, maxChars int) {
		t := strings.TrimSpace(*v)
		if err := textlimit.Chars(field, t, maxChars); err != nil {
			drop(field, completeness.NoteTooLong, *v) // a NUL makes it invalid characters (DroppedNote)
			t = ""
		}
		*v = t
	}
	text(FieldDosageForm, &spec.DosageForm, DosageFormMaxLength)
	text(FieldPackSize, &spec.PackSize, PackSizeMaxLength)
	if h := strings.TrimSpace(spec.HSNCode); h != "" {
		code, err := NewHSN(h)
		if err != nil {
			drop(FieldHSNCode, completeness.NoteInvalid, spec.HSNCode)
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
		drop(FieldGSTRate, completeness.NoteInvalid, spec.GSTRateID)
		spec.GSTRateID, spec.GSTRateBps = "", 0
	case !commercepolicy.IsGSTSlab(spec.GSTRateBps):
		drop(FieldGSTRate, completeness.NoteInvalid, strconv.Itoa(spec.GSTRateBps))
		spec.GSTRateID, spec.GSTRateBps = "", 0
	}
	text("product_category", &spec.ProductCategory, ProductCategoryMaxLength)
	text("manufacturer", &spec.Manufacturer, ManufacturerMaxLen)
	// a key too long or with a NUL names no supplier (a supplier key is bounded the same): nothing to wait on, and no note
	if k := strings.TrimSpace(spec.PendingMakerKey); textlimit.Chars("pending_maker_key", k, bulkimport.MaxSourceKeyRunes) != nil {
		spec.PendingMakerKey = ""
	} else {
		spec.PendingMakerKey = k
	}
	text("composition", &spec.Composition, CompositionMaxLen)
	if c := strings.TrimSpace(spec.DrugScheduleClassID); c != "" && !isUUID(c) {
		drop(FieldDrugSchedule, completeness.NoteInvalid, spec.DrugScheduleClassID)
		spec.DrugScheduleClassID = ""
	} else {
		spec.DrugScheduleClassID = c
	}
	if spec.DefaultSaleRatePaise < 0 || spec.DefaultSaleRatePaise > DefaultSaleRateMaxPaise {
		drop("default_sale_rate_paise", completeness.NoteInvalid, strconv.FormatInt(spec.DefaultSaleRatePaise, 10))
		spec.DefaultSaleRatePaise = 0
	}
	return spec, notes
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// NewImported constructs a product a workbook import created: SKU and Name are required, every
// catalogue field may be missing ([Product.MissingFields] names them), the product starts
// active or inactive as the row says, with the default alert threshold. A value that is
// present must be valid ([NormaliseImport] drops the invalid ones first). It records [Registered]
// (source import, with origin), which the repository batches into one integration event per chunk. actor and operator are its author ([completeness.CheckAuthor]). Returns
// [ErrInvalid] (wrapped) on violation.
func NewImported(id ID, tenantID tenant.ID, actor membership.ID, operator uuid.UUID, origin bulkimport.Origin, spec ImportSpec, now time.Time) (*Product, error) {
	if origin == (bulkimport.Origin{}) {
		return nil, fmt.Errorf("%w: origin required (the import and the row's source key)", ErrInvalid)
	}
	for _, f := range []struct{ name, val string }{{"id", id.String()}, {"tenantID", tenantID.String()}} {
		if err := validateUUID(f.name, f.val); err != nil {
			return nil, err
		}
	}
	if err := completeness.CheckAuthor(actor.String(), operator); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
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
	pendingKey := strings.TrimSpace(spec.PendingMakerKey)
	if err := textlimit.Chars("pending_maker_key", pendingKey, bulkimport.MaxSourceKeyRunes); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if hsn != "" {
		code, err := NewHSN(hsn)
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
	p := &Product{
		id: id, tenantID: tenantID, sku: sku, name: name,
		dosageForm: dosage, packSize: packSize, hsnCode: hsn,
		gstRateBps: spec.GSTRateBps, hasGSTRate: hasRate, gstRateID: extra.gstRateID,
		manufacturer: manufacturer, isActive: spec.Active, ownBrand: ownBrand,
		expiryAlertThresholdDays: ExpiryAlertThresholdDaysDefault, productCategory: category,
		defaultSaleRatePaise: spec.DefaultSaleRatePaise, composition: extra.composition,
		drugScheduleClassID: extra.drugScheduleClassID,
		createdBy:           actor, operatorPersonID: operator,
		origin:          origin,
		pendingMakerKey: pendingKey,
		createdAt:       now, updatedAt: now,
	}
	p.record(Registered{ProductID: id, TenantID: tenantID, ActorID: actor, Source: SourceImport, Origin: origin, At: now})
	return p, nil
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

// Fill sets missing catalogue fields; nil leaves a field alone.
type Fill struct {
	DosageForm, PackSize, HSNCode *string
}

// Fill sets the given fields the product misses. A field it already has is
// [completeness.ErrAlreadySet] (an [*completeness.AlreadySetError] naming every such field)
// unless the value is the same; a fill never clears (an empty value is [ErrInvalid]). Every
// value is checked before any is set, so a refused fill changes nothing. A fill that sets a
// field records an UpdatedEvent naming the filled fields, by actorID; the same values again
// change nothing and record nothing.
func (p *Product) Fill(actorID membership.ID, f Fill, now time.Time) error {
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
			code, err := NewHSN(v)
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
		return &completeness.AlreadySetError{Kind: completeness.KindProduct, Fields: already}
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

// PendingMakerKey is the source key of the supplier an import named as this product's maker before the
// supplier landed; "" when the maker linked, a person set it, or the row named none.
func (p *Product) PendingMakerKey() string { return p.pendingMakerKey }

// LinkMaker links the maker an import named, now that its supplier landed: when supplierKey is the key
// the product still waits on, the maker becomes name (the supplier's own) and the wait ends. The rule
// is a no-op, never an error, for any other key and for a product no key waits on (one made by hand,
// already linked, or whose maker a person set: [Product.Update] ends the wait), so a redelivered
// event and a late one change nothing and a hand edit always wins. A change records an UpdatedEvent
// naming the manufacturer, by actorID (the importing member; empty for LeadKart staff). Reports
// whether the product changed.
func (p *Product) LinkMaker(supplierKey, name string, actorID membership.ID, now time.Time) (bool, error) {
	if p.pendingMakerKey == "" || p.pendingMakerKey != supplierKey {
		return false, nil
	}
	name = strings.TrimSpace(name)
	if err := textlimit.Chars("manufacturer", name, ManufacturerMaxLen); err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	p.manufacturer, p.pendingMakerKey = name, ""
	p.updatedAt = now.UTC()
	p.recordEvent(UpdatedEvent{ProductID: p.id, TenantID: p.tenantID, ActorID: actorID, ChangedFields: []string{"manufacturer"}, At: p.updatedAt})
	return true, nil
}
