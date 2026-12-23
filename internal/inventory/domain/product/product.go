// Package product defines the Product aggregate — Inventory catalog master per BRD §6.5 + ADR 0061.
//
// Tenant-scoped; identified by [ID] (UUIDv7). Carries the fields every Batch and order line
// references: SKU, name, dosage form, pack size, HSN code, gst_rate_bps (basis points, never float
// per Stripe canon), manufacturer and is_active (a product is made inactive, never deleted: ADR 0073).
//
// Construct via [New] (invariants enforced) or [UnmarshalFromDB] (repo re-hydration, no re-validation
// per TDL Wild Workouts canon). Batches reference Products by ID only (Vernon IDDD ch.10);
// cross-aggregate consistency via same-tx outbox in the application layer.
package product

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// Length / value bounds — mirrors the migration's CHECK constraints (single source of truth).
const (
	SKUMinLength        = 1
	SKUMaxLength        = 64
	NameMinLength       = 1
	NameMaxLength       = 200
	DosageFormMinLength = 1
	DosageFormMaxLength = 50
	PackSizeMinLength   = 1
	PackSizeMaxLength   = 100
	HSNCodeMinLength    = 4 // shortest HSN code; the full rule lives in hsn.go
	HSNCodeMaxLength    = 8 // longest HSN code (the DB CHECK still allows up to 10: rows stored before the rule)
	ManufacturerMaxLen  = 200
	// ReorderLevelMin floors the reorder_level field. 0 disables the
	// per-product reorder alert (the ReorderScanJob skips zero rows).
	ReorderLevelMin = 0
	// ReorderLevelMax is the largest value the int column holds.
	ReorderLevelMax = math.MaxInt32
	// ExpiryAlertThresholdDaysMin / Default — per BRD §6.5.
	ExpiryAlertThresholdDaysMin     = 0
	ExpiryAlertThresholdDaysDefault = 90
	// ExpiryAlertThresholdDaysMax is 100 years: the expiry scan adds the
	// threshold to a date, so it must stay inside the date range.
	ExpiryAlertThresholdDaysMax = 36500
	// ProductCategory bounds — mirror the migration's CHECK + DEFAULT.
	ProductCategoryMinLength = 1
	ProductCategoryMaxLength = 64
	ProductCategoryDefault   = "General"

	// Optional catalogue text; mirror the migration CHECKs.
	GenericNameMaxLen      = 200
	CompositionMaxLen      = 1000
	StorageConditionMaxLen = 200
	// DefaultSaleRateMaxPaise caps the default sale rate (Rs 100 crore, the line cap).
	DefaultSaleRateMaxPaise = 100_00_00_000 * 100
)

// ErrInvalid is returned (wrapped via %w) by [New] and [Update] on invariant violation.
var ErrInvalid = errs.New(errs.KindInvalidInput, "product", "invalid product")

// ErrInactive is returned when an action that needs an active product (a new batch) targets an
// inactive one. Inactive products stay readable and keep their batches and stock; they are
// never deleted (ADR 0073).
var ErrInactive = errs.New(errs.KindConflict, "product", "product is inactive")

// ID is the Product primary key — UUIDv7 string. Distinct type prevents accidental swap with other domain IDs.
type ID string

// IsZero reports whether ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// Spec is the input to [New]. Invariants are validated inside New.
type Spec struct {
	SKU                      string
	Name                     string
	DosageForm               string
	PackSize                 string
	HSNCode                  string
	GSTRateBps               int
	Manufacturer             string
	ReorderLevel             int
	ExpiryAlertThresholdDays int
	ProductCategory          string
	// GSTRateID is the entry of the company GST rate list the product uses; the
	// application layer resolves it (GSTRateBps is that entry's rate). Optional at
	// the domain: a UUID when given.
	GSTRateID string
	// DefaultSaleRatePaise is the rate offered on a quotation line (0: none).
	DefaultSaleRatePaise int64
	GenericName          string
	Composition          string
	StorageCondition     string
	// DrugScheduleClassID is the company drug schedule class (an id from its own
	// list); empty means the product carries none. Nothing here knows any class.
	DrugScheduleClassID string
	// OwnBrand says whether the company sells the product under its own brand; nil when not known.
	OwnBrand *bool
}

// UpdateSpec is the partial-update input for [Product.Update].
// Only non-nil fields are applied; matching values are no-ops (no event emitted).
// ChangedFields on the resulting event surfaces the diff.
type UpdateSpec struct {
	Name                     *string
	GSTRateBps               *int
	Manufacturer             *string
	ReorderLevel             *int
	ExpiryAlertThresholdDays *int
	ProductCategory          *string
	// GSTRateID with GSTRateBps moves the product to another entry of the company
	// rate list (the application layer resolves both).
	GSTRateID            *string
	DefaultSaleRatePaise *int64
	GenericName          *string
	Composition          *string
	StorageCondition     *string
	// DrugScheduleClassID sets the class; a pointer to "" clears it.
	DrugScheduleClassID *string
	// OwnBrand says whether the company sells the product under its own brand.
	OwnBrand *bool
}

// Product is the aggregate root.
//
// Invariants enforced by [New] and [Update]:
//   - id + tenantID non-zero
//   - SKU trimmed + upper-cased, 1..SKUMaxLength
//   - Name trimmed, 1..NameMaxLength
//   - DosageForm + PackSize trimmed, length-bounded
//   - HSNCode trimmed, 4, 6 or 8 digits, leading zero allowed (hsn.go)
//   - GSTRateBps a GST 2.0 slab: 0, 500, 1800 or 4000 (basis points; 1800 = 18%)
//   - Manufacturer trimmed, <=ManufacturerMaxLen
//
// [NewImported] (the workbook importer) relaxes the catalogue fields: dosage form, pack size, HSN code
// and the GST rate may be missing, and [Product.MissingFields] names them. A missing field is
// set later by [Product.Fill] (or, for the rate, [Product.Update]) and never cleared.
type Product struct {
	id         ID
	tenantID   tenancy.ID
	sku        string
	name       string
	dosageForm string
	packSize   string
	hsnCode    string
	gstRateBps int
	// hasGSTRate is false for an imported product without a rate (gst_rate is missing).
	hasGSTRate   bool
	manufacturer string
	// pendingMakerKey is the source key of the supplier an import named as the maker before it landed; set by
	// the import, cleared when [Product.LinkMaker] links it or a person sets the maker by hand. "" otherwise.
	pendingMakerKey string
	isActive        bool
	// ownBrand is whether the company sells it under its own brand; nil when not known.
	ownBrand                 *bool
	reorderLevel             int
	expiryAlertThresholdDays int
	productCategory          string
	gstRateID                string
	defaultSaleRatePaise     int64
	genericName              string
	composition              string
	storageCondition         string
	drugScheduleClassID      string
	// createdBy is the member who created the record (by hand or by import); operatorPersonID the
	// LeadKart staff person who imported it inside operator scope (ADR 0080). Exactly one is set.
	createdBy        memberid.ID
	operatorPersonID uuid.UUID
	// origin is the import and source key the product landed from; zero for one made by hand.
	origin    bulkimport.Origin
	createdAt time.Time
	updatedAt time.Time
	events    []Event
}

// checkGSTRate is the one rate rule: a GST 2.0 slab (0, 5, 18 or 40%). Pre-launch no product carries a
// rate from before GST 2.0, so the retired 12% and 28% are refused like any other rate.
func checkGSTRate(rateBps int) error {
	if !commercepolicy.IsGSTSlab(rateBps) {
		return fmt.Errorf("%w: gst_rate_bps %d is not a GST slab %v", ErrInvalid, rateBps, commercepolicy.GSTSlabsBps())
	}
	return nil
}

// validateUUID enforces the H6 reviewer rule: every domain ID must parse as a
// UUID at AGGREGATE-CONSTRUCTION time, not later at the adapter boundary.
func validateUUID(name, val string) error {
	val = strings.TrimSpace(val)
	if val == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(val); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// New constructs a Product, validates all invariants, and records [Registered] (source manual).
// Returns ErrInvalid (wrapped) on violation.
// actorID populates Registered.ActorID for the integration mapper.
// now is the explicit clock instant; the aggregate has no temporal dependency.
func New(id ID, tenantID tenancy.ID, actorID memberid.ID, spec Spec, now time.Time) (*Product, error) {
	if err := validateUUID("id", id.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("tenantID", tenantID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("actorID", actorID.String()); err != nil {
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
	dosage, err := validateBoundedTrim(spec.DosageForm, "dosage_form", DosageFormMinLength, DosageFormMaxLength)
	if err != nil {
		return nil, err
	}
	packSize, err := validateBoundedTrim(spec.PackSize, "pack_size", PackSizeMinLength, PackSizeMaxLength)
	if err != nil {
		return nil, err
	}
	hsnCode, err := NewHSN(spec.HSNCode) // the one HSN rule: trimmed, 4/6/8 digits, leading zero allowed
	if err != nil {
		return nil, fmt.Errorf("%w: hsn_code: %w", ErrInvalid, err)
	}
	hsn := hsnCode.String()
	if err := checkGSTRate(spec.GSTRateBps); err != nil {
		return nil, err
	}
	manufacturer := strings.TrimSpace(spec.Manufacturer)
	if err := textlimit.Chars("manufacturer", manufacturer, ManufacturerMaxLen); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := validateAlertLevels(spec.ReorderLevel, spec.ExpiryAlertThresholdDays); err != nil {
		return nil, err
	}
	category := strings.TrimSpace(spec.ProductCategory)
	if category == "" {
		category = ProductCategoryDefault
	}
	if err := textlimit.Chars("product_category", category, ProductCategoryMaxLength); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	extra, err := validateCatalogue(spec)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	p := &Product{
		createdBy:                actorID,
		gstRateID:                extra.gstRateID,
		defaultSaleRatePaise:     spec.DefaultSaleRatePaise,
		genericName:              extra.genericName,
		composition:              extra.composition,
		storageCondition:         extra.storageCondition,
		drugScheduleClassID:      extra.drugScheduleClassID,
		id:                       id,
		tenantID:                 tenantID,
		sku:                      sku,
		name:                     name,
		dosageForm:               dosage,
		packSize:                 packSize,
		hsnCode:                  hsn,
		gstRateBps:               spec.GSTRateBps,
		hasGSTRate:               true,
		manufacturer:             manufacturer,
		isActive:                 true,
		reorderLevel:             spec.ReorderLevel,
		expiryAlertThresholdDays: spec.ExpiryAlertThresholdDays,
		productCategory:          category,
		createdAt:                now,
		updatedAt:                now,
	}
	if spec.OwnBrand != nil {
		own := *spec.OwnBrand
		p.ownBrand = &own
	}
	p.record(Registered{ProductID: id, TenantID: tenantID, ActorID: actorID, Source: SourceManual, At: now})
	return p, nil
}

// ID returns the Product's primary key.
func (p *Product) ID() ID { return p.id }

// Origin is the import and source key the product landed from; ok is false for a product made by hand.
func (p *Product) Origin() (o bulkimport.Origin, ok bool) {
	return p.origin, p.origin != bulkimport.Origin{}
}

// GSTRateID returns the id of the company GST rate list entry the product uses
// (empty for a product that predates the list).
func (p *Product) GSTRateID() string { return p.gstRateID }

// DefaultSaleRatePaise returns the rate offered on a quotation line (0: none).
func (p *Product) DefaultSaleRatePaise() int64 { return p.defaultSaleRatePaise }

// GenericName returns the optional generic name.
func (p *Product) GenericName() string { return p.genericName }

// Composition returns the optional composition text.
func (p *Product) Composition() string { return p.composition }

// StorageCondition returns the optional storage condition text.
func (p *Product) StorageCondition() string { return p.storageCondition }

// DrugScheduleClassID returns the company drug schedule class the product
// carries (empty when none).
func (p *Product) DrugScheduleClassID() string { return p.drugScheduleClassID }

// TenantID returns the FK to [tenant.Tenant].
func (p *Product) TenantID() tenancy.ID { return p.tenantID }

// SKU returns the per-tenant stock-keeping unit (upper-case, trimmed).
func (p *Product) SKU() string { return p.sku }

// Name returns the human-readable product name.
func (p *Product) Name() string { return p.name }

// DosageForm returns the dosage form (Tablet, Capsule, Syrup, ...).
func (p *Product) DosageForm() string { return p.dosageForm }

// PackSize returns the pack-size descriptor ("10x10", "100ml bottle", ...).
func (p *Product) PackSize() string { return p.packSize }

// HSNCode returns the Indian HSN code (4, 6 or 8 digits for a product created
// under the current rule).
func (p *Product) HSNCode() string { return p.hsnCode }

// GSTRateBps returns the GST rate in basis points (1800 = 18.00%; never float) and whether the
// product has one: an imported product may have none (its gst_rate is missing).
func (p *Product) GSTRateBps() (int, bool) { return p.gstRateBps, p.hasGSTRate }

// OwnBrand reports whether the company sells the product under its own brand; nil when not known.
func (p *Product) OwnBrand() *bool {
	if p.ownBrand == nil {
		return nil
	}
	v := *p.ownBrand
	return &v
}

// CreatedBy is the member who created the product (by hand or by import); zero only when
// LeadKart staff imported it ([Product.OperatorPersonID]).
func (p *Product) CreatedBy() memberid.ID { return p.createdBy }

// OperatorPersonID is the LeadKart staff person who imported the product inside operator scope;
// uuid.Nil otherwise.
func (p *Product) OperatorPersonID() uuid.UUID { return p.operatorPersonID }

// Manufacturer returns the declared manufacturer name (may be empty).
func (p *Product) Manufacturer() string { return p.manufacturer }

// IsActive reports whether the product is active. An inactive product is still readable and
// keeps its batches and stock, but takes no new batch (ADR 0073).
func (p *Product) IsActive() bool { return p.isActive }

// ReorderLevel returns the per-product reorder threshold (units). When
// total live-batch quantity_on_hand falls strictly below this value the
// daily ReorderScanJob emits ProductBelowReorderLevelV1. 0 disables.
func (p *Product) ReorderLevel() int { return p.reorderLevel }

// ExpiryAlertThresholdDays returns the look-ahead window (days) the
// ExpiryScanJob uses to detect batches nearing expiry. BRD default 90.
func (p *Product) ExpiryAlertThresholdDays() int { return p.expiryAlertThresholdDays }

// ProductCategory returns the product's BRD §6.5 category. It carries no GST
// rate (the product takes the rate of its company GST rate entry) and matches
// lead ProductRanges for catalogue browsing.
func (p *Product) ProductCategory() string { return p.productCategory }

// CreatedAt returns the creation timestamp (immutable).
func (p *Product) CreatedAt() time.Time { return p.createdAt }

// UpdatedAt returns the most recent mutation timestamp.
func (p *Product) UpdatedAt() time.Time { return p.updatedAt }

// Update applies a partial-update spec; only non-nil fields are applied.
// Matching values are no-ops (no event emitted).
// Emits [UpdatedEvent] with ChangedFields sorted alphabetically.
// Returns [ErrInvalid] on validation failure.
func (p *Product) Update(actorID memberid.ID, spec UpdateSpec, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	changed := []string{}
	if spec.Name != nil {
		n, err := validateBoundedTrim(*spec.Name, "name", NameMinLength, NameMaxLength)
		if err != nil {
			return err
		}
		if n != p.name {
			p.name = n
			changed = append(changed, "name")
		}
	}
	if spec.GSTRateBps != nil {
		v := *spec.GSTRateBps
		if err := checkGSTRate(v); err != nil {
			return err
		}
		if v != p.gstRateBps || !p.hasGSTRate {
			p.gstRateBps, p.hasGSTRate = v, true
			changed = append(changed, "gst_rate_bps")
		}
	}
	if spec.Manufacturer != nil {
		m := strings.TrimSpace(*spec.Manufacturer)
		if err := textlimit.Chars("manufacturer", m, ManufacturerMaxLen); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if m != p.manufacturer {
			p.manufacturer = m
			p.pendingMakerKey = "" // a hand edit settles the maker for good
			changed = append(changed, "manufacturer")
		}
	}
	// Both groups are derived before either is applied, so a refused update changes nothing more.
	ext, err := extendedAfter(extended{p.reorderLevel, p.expiryAlertThresholdDays, p.productCategory}, spec)
	if err != nil {
		return err
	}
	cat, err := catalogueAfter(p, spec)
	if err != nil {
		return err
	}
	changed = append(changed, p.setExtended(ext)...)
	changed = append(changed, p.setCatalogue(cat)...)
	changed = append(changed, p.applyOwnBrand(spec.OwnBrand)...)
	if len(changed) == 0 {
		return nil
	}
	slices.Sort(changed)
	now = now.UTC()
	p.updatedAt = now
	p.recordEvent(UpdatedEvent{
		ProductID:     p.id,
		TenantID:      p.tenantID,
		ActorID:       actorID,
		ChangedFields: changed,
		At:            now,
	})
	return nil
}

// extended is the Phase A.3 optional fields: reorder level, expiry-alert threshold, product category.
type extended struct {
	reorderLevel, expiryAlertThresholdDays int
	productCategory                        string
}

// extendedAfter is the extended fields once spec applies to cur, or the rule it breaks. Both levels
// are checked together. Pure: split out of [Product.Update] to keep that method under the
// cyclomatic-complexity gate.
func extendedAfter(cur extended, spec UpdateSpec) (extended, error) {
	if spec.ReorderLevel != nil {
		cur.reorderLevel = *spec.ReorderLevel
	}
	if spec.ExpiryAlertThresholdDays != nil {
		cur.expiryAlertThresholdDays = *spec.ExpiryAlertThresholdDays
	}
	if err := validateAlertLevels(cur.reorderLevel, cur.expiryAlertThresholdDays); err != nil {
		return extended{}, err
	}
	if spec.ProductCategory != nil {
		c := strings.TrimSpace(*spec.ProductCategory)
		if c == "" {
			c = ProductCategoryDefault
		}
		if err := textlimit.Chars("product_category", c, ProductCategoryMaxLength); err != nil {
			return extended{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		cur.productCategory = c
	}
	return cur, nil
}

// setExtended stores derived extended fields and returns the names that changed.
func (p *Product) setExtended(next extended) []string {
	changed := []string{}
	if next.reorderLevel != p.reorderLevel {
		p.reorderLevel = next.reorderLevel
		changed = append(changed, "reorder_level")
	}
	if next.expiryAlertThresholdDays != p.expiryAlertThresholdDays {
		p.expiryAlertThresholdDays = next.expiryAlertThresholdDays
		changed = append(changed, "expiry_alert_threshold_days")
	}
	if next.productCategory != p.productCategory {
		p.productCategory = next.productCategory
		changed = append(changed, "product_category")
	}
	return changed
}

// catalogueNext is the G2 catalogue fields once spec applies: the validated stored forms plus the
// default sale rate, which validation leaves as given.
type catalogueNext struct {
	catalogue
	defaultSaleRatePaise int64
}

// catalogueAfter derives the G2 catalogue fields (GST rate list entry, default sale rate, optional
// texts, drug schedule class) from spec, validated as a whole, or the rule they break. Pure.
func catalogueAfter(p *Product, spec UpdateSpec) (catalogueNext, error) {
	next := Spec{
		GSTRateID: p.gstRateID, DefaultSaleRatePaise: p.defaultSaleRatePaise, GenericName: p.genericName,
		Composition: p.composition, StorageCondition: p.storageCondition, DrugScheduleClassID: p.drugScheduleClassID,
	}
	if spec.GSTRateID != nil {
		next.GSTRateID = *spec.GSTRateID
	}
	if spec.DefaultSaleRatePaise != nil {
		next.DefaultSaleRatePaise = *spec.DefaultSaleRatePaise
	}
	if spec.GenericName != nil {
		next.GenericName = *spec.GenericName
	}
	if spec.Composition != nil {
		next.Composition = *spec.Composition
	}
	if spec.StorageCondition != nil {
		next.StorageCondition = *spec.StorageCondition
	}
	if spec.DrugScheduleClassID != nil {
		next.DrugScheduleClassID = *spec.DrugScheduleClassID
	}
	v, err := validateCatalogue(next)
	return catalogueNext{v, next.DefaultSaleRatePaise}, err
}

// setCatalogue stores derived catalogue fields and returns the names that changed.
func (p *Product) setCatalogue(v catalogueNext) []string {
	var changed []string
	set := func(field string, differs bool, apply func()) {
		if differs {
			apply()
			changed = append(changed, field)
		}
	}
	set("gst_rate_id", v.gstRateID != p.gstRateID, func() { p.gstRateID = v.gstRateID })
	set("default_sale_rate_paise", v.defaultSaleRatePaise != p.defaultSaleRatePaise, func() { p.defaultSaleRatePaise = v.defaultSaleRatePaise })
	set("generic_name", v.genericName != p.genericName, func() { p.genericName = v.genericName })
	set("composition", v.composition != p.composition, func() { p.composition = v.composition })
	set("storage_condition", v.storageCondition != p.storageCondition, func() { p.storageCondition = v.storageCondition })
	set("drug_schedule", v.drugScheduleClassID != p.drugScheduleClassID, func() { p.drugScheduleClassID = v.drugScheduleClassID })
	return changed
}

type catalogue struct {
	gstRateID, genericName, composition, storageCondition, drugScheduleClassID string
}

// validateCatalogue checks the G2 catalogue fields of a spec and returns their
// stored (trimmed) form.
func validateCatalogue(spec Spec) (catalogue, error) {
	var c catalogue
	for _, f := range []struct {
		name, in string
		out      *string
	}{
		{"gst_rate_id", spec.GSTRateID, &c.gstRateID},
		{"drug_schedule", spec.DrugScheduleClassID, &c.drugScheduleClassID},
	} {
		v := strings.TrimSpace(f.in)
		if v != "" {
			if _, err := uuid.Parse(v); err != nil {
				return catalogue{}, fmt.Errorf("%w: %s is not a valid uuid", ErrInvalid, f.name)
			}
		}
		*f.out = v
	}
	if spec.DefaultSaleRatePaise < 0 || spec.DefaultSaleRatePaise > DefaultSaleRateMaxPaise {
		return catalogue{}, fmt.Errorf("%w: default_sale_rate_paise %d not in [0,%d]", ErrInvalid, spec.DefaultSaleRatePaise, DefaultSaleRateMaxPaise)
	}
	for _, f := range []struct {
		name string
		in   string
		max  int
		out  *string
	}{
		{"generic_name", spec.GenericName, GenericNameMaxLen, &c.genericName},
		{"composition", spec.Composition, CompositionMaxLen, &c.composition},
		{"storage_condition", spec.StorageCondition, StorageConditionMaxLen, &c.storageCondition},
	} {
		v := strings.TrimSpace(f.in)
		if err := textlimit.Chars(f.name, v, f.max); err != nil {
			return catalogue{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		*f.out = v
	}
	return c, nil
}

// Activate makes the product active again and emits [ActivatedEvent]. Idempotent: an already
// active product is a no-op (no event).
func (p *Product) Activate(actorID memberid.ID, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	if p.isActive {
		return nil
	}
	now = now.UTC()
	p.isActive = true
	p.updatedAt = now
	p.recordEvent(ActivatedEvent{ProductID: p.id, TenantID: p.tenantID, ActorID: actorID, At: now})
	return nil
}

// Deactivate makes the product inactive and emits [DeactivatedEvent]. A product is never
// deleted: it stays readable and keeps its batches and stock (ADR 0073). Idempotent: an already
// inactive product is a no-op (no event).
func (p *Product) Deactivate(actorID memberid.ID, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	if !p.isActive {
		return nil
	}
	now = now.UTC()
	p.isActive = false
	p.updatedAt = now
	p.recordEvent(DeactivatedEvent{ProductID: p.id, TenantID: p.tenantID, ActorID: actorID, At: now})
	return nil
}

// Snapshot is the persistence-layer projection consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID         ID
	TenantID   tenancy.ID
	SKU        string
	Name       string
	DosageForm string
	PackSize   string
	HSNCode    string
	// GSTRateBps is nil for a product without a rate.
	GSTRateBps   *int
	Manufacturer string
	IsActive     bool
	// PendingMakerKey is the source key of an imported maker not yet linked; "" otherwise.
	PendingMakerKey          string
	ReorderLevel             int
	ExpiryAlertThresholdDays int
	ProductCategory          string
	GSTRateID                string
	DefaultSaleRatePaise     int64
	GenericName              string
	Composition              string
	StorageCondition         string
	DrugScheduleClassID      string
	OwnBrand                 *bool
	// CreatedBy and OperatorPersonID are the author of an imported product; both zero otherwise.
	CreatedBy        memberid.ID
	OperatorPersonID uuid.UUID
	// Origin is the import and source key the product landed from; zero for one made by hand.
	Origin    bulkimport.Origin
	CreatedAt time.Time
	UpdatedAt time.Time
}

// UnmarshalFromDB re-hydrates a Product from persistence.
// Repository-only — does not re-validate (trust the DB) and does not emit events.
func UnmarshalFromDB(s Snapshot) *Product {
	cat := s.ProductCategory
	if cat == "" {
		cat = ProductCategoryDefault
	}
	p := &Product{
		id:                       s.ID,
		tenantID:                 s.TenantID,
		sku:                      s.SKU,
		name:                     s.Name,
		dosageForm:               s.DosageForm,
		packSize:                 s.PackSize,
		hsnCode:                  s.HSNCode,
		ownBrand:                 s.OwnBrand,
		createdBy:                s.CreatedBy,
		operatorPersonID:         s.OperatorPersonID,
		origin:                   s.Origin,
		manufacturer:             s.Manufacturer,
		pendingMakerKey:          s.PendingMakerKey,
		isActive:                 s.IsActive,
		reorderLevel:             s.ReorderLevel,
		expiryAlertThresholdDays: s.ExpiryAlertThresholdDays,
		productCategory:          cat,
		gstRateID:                s.GSTRateID,
		defaultSaleRatePaise:     s.DefaultSaleRatePaise,
		genericName:              s.GenericName,
		composition:              s.Composition,
		storageCondition:         s.StorageCondition,
		drugScheduleClassID:      s.DrugScheduleClassID,
		createdAt:                s.CreatedAt,
		updatedAt:                s.UpdatedAt,
	}
	if s.GSTRateBps != nil {
		p.gstRateBps, p.hasGSTRate = *s.GSTRateBps, true
	}
	return p
}

// PullEvents drains and returns recorded domain events, then clears the slice.
// The repository calls this once per persist and writes events to the outbox in the same tx.
func (p *Product) PullEvents() []Event {
	if len(p.events) == 0 {
		return nil
	}
	out := p.events
	p.events = nil
	return out
}

func (p *Product) recordEvent(e Event) {
	p.events = append(p.events, e)
}

// validateAlertLevels bounds the reorder level and the expiry-alert threshold.
func validateAlertLevels(reorderLevel, thresholdDays int) error {
	if reorderLevel < ReorderLevelMin || reorderLevel > ReorderLevelMax {
		return fmt.Errorf("%w: reorder_level %d not in [%d,%d]",
			ErrInvalid, reorderLevel, ReorderLevelMin, ReorderLevelMax)
	}
	if thresholdDays < ExpiryAlertThresholdDaysMin || thresholdDays > ExpiryAlertThresholdDaysMax {
		return fmt.Errorf("%w: expiry_alert_threshold_days %d not in [%d,%d]",
			ErrInvalid, thresholdDays, ExpiryAlertThresholdDaysMin, ExpiryAlertThresholdDaysMax)
	}
	return nil
}

func validateSKU(raw string) (string, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", fmt.Errorf("%w: sku required", ErrInvalid)
	}
	// The column CHECK counts characters (length()), so the limit does too; the
	// same check refuses U+0000, which a text column cannot hold.
	if err := textlimit.Chars("sku", trimmed, SKUMaxLength); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return trimmed, nil
}

func validateBoundedTrim(raw, field string, min, max int) (string, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "", fmt.Errorf("%w: %s required", ErrInvalid, field)
	}
	// Limits are in CHARACTERS, the unit of the column CHECK (length()); the
	// same check refuses U+0000, which a text column cannot hold.
	if err := textlimit.Chars(field, t, max); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if n := utf8.RuneCountInString(t); n < min {
		return "", fmt.Errorf("%w: %s length %d below the minimum %d", ErrInvalid, field, n, min)
	}
	return t, nil
}

// record records the fact that the aggregate was registered: the one thing a factory records, whatever
// path made it (design 2026-12-12 section 4.8).
func (p *Product) record(e Registered) { p.recordEvent(e) }

// applyOwnBrand is the own-brand part of [Product.Update]; nil leaves it as it is.
func (p *Product) applyOwnBrand(v *bool) []string {
	if v == nil || (p.ownBrand != nil && *p.ownBrand == *v) {
		return nil
	}
	own := *v
	p.ownBrand = &own
	return []string{"own_brand"}
}
