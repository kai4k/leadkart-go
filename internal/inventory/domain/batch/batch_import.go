package batch

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// The field codes of the batch gaps, in the order [Batch.MissingFields] lists them.
const (
	// FieldBatchNumber is missing only on an imported batch (MARG's "no batch" row, owner 2026-12-14): the
	// number is printed on every invoice, so such a batch is never reserved or sold until a person sets
	// it ([ErrBatchNumberMissing]).
	FieldBatchNumber                = "batch_number"
	FieldExpiryDate                 = "expiry_date"
	FieldMRP                        = "mrp"
	FieldPurchasePrice              = "purchase_price"
	FieldManufacturerName           = "manufacturer_name"
	FieldManufacturingLicenceNumber = "manufacturing_licence_number"
	// FieldOpeningStock is missing only on an imported batch whose opening stock was a fraction (owner
	// 2026-12-14): it landed with no stock, never rounded, and the gap holds the value as imported until any
	// movement counts the stock in. It blocks nothing: a batch with no stock has nothing to sell.
	FieldOpeningStock = "opening_stock"
	// FieldManufactureDate is fill-only but never a gap: it is optional on every batch.
	FieldManufactureDate = "manufacture_date"
)

// GapFields is every field a batch may miss, in the order [Batch.MissingFields] lists them.
func GapFields() []string {
	return []string{FieldBatchNumber, FieldExpiryDate, FieldMRP, FieldPurchasePrice, FieldManufacturerName, FieldManufacturingLicenceNumber, FieldOpeningStock}
}

// ImportSpec is one batch row of a workbook import, as the import handler read it. Every printed
// value may be missing, the batch number too.
type ImportSpec struct {
	BatchNumber string
	// ExpiryDate is the last day of the printed month; ManufactureDate any day before it. The
	// zero time is none.
	ExpiryDate, ManufactureDate time.Time
	// SupplierID is the supplier the manufacturer resolved to (by source key or exact name); ""
	// when it stays text.
	ManufacturerName, ManufacturingLicenceNumber, SupplierID string
	// MRPPaise and PurchasePricePaise are nil when the row has none.
	MRPPaise, PurchasePricePaise *int64
	// PendingMakerKey is the source key of the supplier the row named as its maker when that supplier had not
	// landed: [Batch.LinkMaker] links it when it does. "" when the maker linked or none was named.
	PendingMakerKey string
	// OpeningStockPending is the opening stock the import could not take in (a fraction), as the file had it;
	// "" when the stock was taken in or there was none.
	OpeningStockPending string
}

// NormaliseImport drops each invalid optional value of spec, noting it, and trims the text it
// keeps; the batch is then created incomplete. An expiry that is not a month end is dropped; a
// manufacture date not before the expiry is dropped (the expiry is the field that matters). The
// batch number is [NewImported]'s to judge.
func NormaliseImport(spec ImportSpec) (ImportSpec, []completeness.Note) {
	var notes []completeness.Note
	drop := func(field, code, original string) {
		notes = append(notes, completeness.DroppedNote(field, code, original))
	}
	if !spec.ExpiryDate.IsZero() && !expiry.IsMonthEnd(spec.ExpiryDate) {
		drop(FieldExpiryDate, completeness.NoteInvalid, spec.ExpiryDate.Format(time.DateOnly))
		spec.ExpiryDate = time.Time{}
	}
	if checkDates(spec.ManufactureDate, spec.ExpiryDate) != nil {
		drop(FieldManufactureDate, completeness.NoteInvalid, spec.ManufactureDate.Format(time.DateOnly))
		spec.ManufactureDate = time.Time{}
	}
	text := func(field string, v *string, maxChars int) {
		t := strings.TrimSpace(*v)
		if err := textlimit.Chars(field, t, maxChars); err != nil {
			drop(field, completeness.NoteTooLong, *v) // a NUL makes it invalid characters (DroppedNote)
			t = ""
		}
		*v = t
	}
	text(FieldManufacturerName, &spec.ManufacturerName, ManufacturerNameMaxLen)
	text(FieldManufacturingLicenceNumber, &spec.ManufacturingLicenceNumber, ManufacturingLicenceMax)
	// a key too long or with a NUL names no supplier: nothing to wait on, and no note
	if k := strings.TrimSpace(spec.PendingMakerKey); textlimit.Chars("pending_maker_key", k, bulkimport.MaxSourceKeyRunes) != nil {
		spec.PendingMakerKey = ""
	} else {
		spec.PendingMakerKey = k
	}
	if s := strings.TrimSpace(spec.SupplierID); s != "" {
		if _, err := uuid.Parse(s); err != nil {
			drop("supplier_id", completeness.NoteInvalid, spec.SupplierID)
			s = ""
		}
		spec.SupplierID = s
	}
	for _, m := range []struct {
		field string
		v     **int64
	}{{FieldMRP, &spec.MRPPaise}, {FieldPurchasePrice, &spec.PurchasePricePaise}} {
		if *m.v != nil && **m.v < 0 {
			drop(m.field, completeness.NoteInvalid, strconv.FormatInt(**m.v, 10))
			*m.v = nil
		}
	}
	return spec, notes
}

// NewImported constructs a batch a workbook import created: every printed field may be missing, the
// batch number too ([Batch.MissingFields] names them); a value that is present must
// be valid ([NormaliseImport] drops the invalid ones first). It starts with no stock (the import
// takes the opening stock in as an inbound movement). It records no domain event: the import
// emits one integration event per committed chunk, never one per batch. actor and operator are
// its author ([completeness.CheckAuthor]). Returns [ErrInvalid] (wrapped) on violation.
func NewImported(id ID, productID product.ID, tenantID tenancy.ID, actor memberid.ID, operator uuid.UUID, origin bulkimport.Origin, spec ImportSpec, now time.Time) (*Batch, error) {
	if origin == (bulkimport.Origin{}) {
		return nil, fmt.Errorf("%w: origin required (the import and the row's source key)", ErrInvalid)
	}
	for _, f := range []struct{ name, val string }{
		{"id", id.String()}, {"product_id", productID.String()}, {"tenant_id", tenantID.String()},
	} {
		if err := validateUUID(f.name, f.val); err != nil {
			return nil, err
		}
	}
	if err := completeness.CheckAuthor(actor.String(), operator); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	bn := strings.TrimSpace(spec.BatchNumber) // "" is a gap ([FieldBatchNumber]); one over its bound is invalid
	var texts [4]string
	for i, f := range []struct {
		field, in string
		maxChars  int
	}{
		{"batch_number", bn, BatchNumberMaxLen},
		{FieldManufacturerName, spec.ManufacturerName, ManufacturerNameMaxLen},
		{FieldManufacturingLicenceNumber, spec.ManufacturingLicenceNumber, ManufacturingLicenceMax},
		{FieldOpeningStock, spec.OpeningStockPending, OpeningStockPendingMaxLen},
	} {
		texts[i] = strings.TrimSpace(f.in)
		if err := textlimit.Chars(f.field, texts[i], f.maxChars); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	if !spec.ExpiryDate.IsZero() && !expiry.IsMonthEnd(spec.ExpiryDate) {
		return nil, fmt.Errorf("%w: expiry_date must be the last day of the printed month", ErrInvalid)
	}
	if err := checkDates(spec.ManufactureDate, spec.ExpiryDate); err != nil {
		return nil, err
	}
	supplier := strings.TrimSpace(spec.SupplierID)
	if supplier != "" {
		if err := validateUUID("supplier_id", supplier); err != nil {
			return nil, err
		}
	}
	b := &Batch{
		id: id, productID: productID, tenantID: tenantID, batchNumber: texts[0],
		manufactureDate: utcOrZero(spec.ManufactureDate), expiryDate: utcOrZero(spec.ExpiryDate),
		manufacturerName: texts[1], manufacturingLicenceNumber: texts[2], supplierID: supplier,
		pendingMakerKey:     strings.TrimSpace(spec.PendingMakerKey),
		openingStockPending: texts[3],
		createdBy:           actor, operatorPersonID: operator, origin: origin,
		createdAt: now.UTC(), updatedAt: now.UTC(),
	}
	if err := checkMoney(spec.MRPPaise, spec.PurchasePricePaise); err != nil {
		return nil, err
	}
	if spec.MRPPaise != nil {
		b.mrpPaise, b.hasMRP = *spec.MRPPaise, true
	}
	if spec.PurchasePricePaise != nil {
		b.purchasePricePaise, b.hasPurchasePrice = *spec.PurchasePricePaise, true
	}
	b.record(Registered{BatchID: id, ProductID: productID, TenantID: tenantID, ActorID: actor, Source: SourceImport, Origin: origin, At: now.UTC()})
	return b, nil
}

// checkMoney checks the given amounts (nil: none): an amount present is never negative.
func checkMoney(mrp, purchase *int64) error {
	for _, m := range []struct {
		field string
		v     *int64
	}{{"mrp_paise", mrp}, {"purchase_price_paise", purchase}} {
		if m.v != nil && *m.v < 0 {
			return fmt.Errorf("%w: %s must be >= 0 (got %d)", ErrInvalid, m.field, *m.v)
		}
	}
	return nil
}

// MissingFields is the batch's gaps (computed, never stored), each with what it blocks, in
// [GapFields] order. Manufacture date is never one.
func (b *Batch) MissingFields() []completeness.Gap {
	var gaps []completeness.Gap
	for _, f := range []struct {
		field   string
		missing bool
	}{
		{FieldBatchNumber, !b.HasBatchNumber()},
		{FieldExpiryDate, !b.HasExpiry()},
		{FieldMRP, !b.hasMRP},
		{FieldPurchasePrice, !b.hasPurchasePrice},
		{FieldManufacturerName, b.manufacturerName == ""},
		{FieldManufacturingLicenceNumber, b.manufacturingLicenceNumber == ""},
		{FieldOpeningStock, b.openingStockPending != ""},
	} {
		if f.missing {
			gaps = append(gaps, completeness.GapOf(completeness.KindBatch, f.field))
		}
	}
	return gaps
}

// Fill sets missing printed fields; nil leaves a field alone.
type Fill struct {
	// BatchNumber is set once on an imported batch that landed without one; unique per product (the
	// repository answers [ErrBatchNumberTaken]).
	BatchNumber                                  *string
	ExpiryDate, ManufactureDate                  *time.Time
	ManufacturerName, ManufacturingLicenceNumber *string
	MRPPaise, PurchasePricePaise                 *int64
	// PriceHidden says the author may not read the purchase price: a stored one then refuses any value,
	// so a matching guess is never confirmed.
	PriceHidden bool
}

// comparablePrice is the stored price a re-sent one may equal; -1, which no price is, when hidden.
func (f Fill) comparablePrice(stored int64) int64 {
	if f.PriceHidden {
		return -1
	}
	return stored
}

// Fill sets the given fields the batch misses, as [product.Product.Fill]: a field it already has
// is [completeness.ErrAlreadySet] (an [*completeness.AlreadySetError] naming every such field)
// unless the value is the same; a fill never clears; every value is checked (the expiry a month
// end, after the manufacture date when both are known) before any is set, so a refused fill
// changes nothing. The business-day bound on the manufacture date is the caller's (as create).
// A fill that sets something bumps the version, as every batch write does, and records a
// [FilledEvent] naming the filled fields and the actor.
func (b *Batch) Fill(actorID memberid.ID, f Fill, now time.Time) error {
	if actorID.IsZero() {
		return fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	next := *b
	var already, filled []string
	note := func(field string, isSet, same bool, apply func()) {
		switch {
		case !isSet:
			apply()
			filled = append(filled, field)
		case !same:
			already = append(already, field)
		}
	}
	if f.ExpiryDate != nil {
		e := utcOrZero(*f.ExpiryDate)
		if e.IsZero() || !expiry.IsMonthEnd(e) {
			return fmt.Errorf("%w: expiry_date must be the last day of the printed month", ErrInvalid)
		}
		note(FieldExpiryDate, b.HasExpiry(), b.expiryDate.Equal(e), func() { next.expiryDate = e })
	}
	if f.ManufactureDate != nil {
		m := utcOrZero(*f.ManufactureDate)
		if m.IsZero() {
			return fmt.Errorf("%w: manufacture_date required", ErrInvalid)
		}
		note(FieldManufactureDate, !b.manufactureDate.IsZero(), b.manufactureDate.Equal(m), func() { next.manufactureDate = m })
	}
	for _, t := range []struct {
		field    string
		in       *string
		cur      string
		dst      *string
		maxChars int
	}{
		{FieldBatchNumber, f.BatchNumber, b.batchNumber, &next.batchNumber, BatchNumberMaxLen},
		{FieldManufacturerName, f.ManufacturerName, b.manufacturerName, &next.manufacturerName, ManufacturerNameMaxLen},
		{FieldManufacturingLicenceNumber, f.ManufacturingLicenceNumber, b.manufacturingLicenceNumber, &next.manufacturingLicenceNumber, ManufacturingLicenceMax},
	} {
		if t.in == nil {
			continue
		}
		v := strings.TrimSpace(*t.in)
		if v == "" {
			return fmt.Errorf("%w: %s required", ErrInvalid, t.field)
		}
		if err := textlimit.Chars(t.field, v, t.maxChars); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		note(t.field, t.cur != "", t.cur == v, func() {
			*t.dst = v
			if t.field == FieldManufacturerName {
				next.pendingMakerKey = "" // a person named the maker; a licence alone does not
			}
		})
	}
	for _, m := range []struct {
		field string
		in    *int64
		cur   int64
		isSet bool
		apply func(int64)
	}{
		{FieldMRP, f.MRPPaise, b.mrpPaise, b.hasMRP, func(v int64) { next.mrpPaise, next.hasMRP = v, true }},
		{FieldPurchasePrice, f.PurchasePricePaise, f.comparablePrice(b.purchasePricePaise), b.hasPurchasePrice, func(v int64) { next.purchasePricePaise, next.hasPurchasePrice = v, true }},
	} {
		if m.in == nil {
			continue
		}
		v := *m.in
		if v < 0 {
			return fmt.Errorf("%w: %s must be >= 0 (got %d)", ErrInvalid, m.field, v)
		}
		note(m.field, m.isSet, m.cur == v, func() { m.apply(v) })
	}
	if len(already) > 0 {
		return &completeness.AlreadySetError{Kind: completeness.KindBatch, Fields: already}
	}
	if err := checkDates(next.manufactureDate, next.expiryDate); err != nil {
		return err
	}
	if len(filled) == 0 {
		return nil
	}
	next.version++
	next.updatedAt = now.UTC()
	*b = next
	b.recordEvent(FilledEvent{
		BatchID: b.id, ProductID: b.productID, TenantID: b.tenantID, ActorID: actorID,
		Fields: filled, At: b.updatedAt,
	})
	return nil
}

// OpeningStockPending is the opening stock an import could not take in (a fraction), as the file had it,
// while it is the gap [FieldOpeningStock]; "" otherwise.
func (b *Batch) OpeningStockPending() string { return b.openingStockPending }

// PendingMakerKey is the source key of the supplier an import named as this batch's maker before the
// supplier landed; "" when the maker linked, a person named it, or the row named none.
func (b *Batch) PendingMakerKey() string { return b.pendingMakerKey }

// LinkMaker links the maker an import named, now that its supplier landed: when supplierKey is the key
// the batch still waits on, it sets what [ImportSpec.Normalise] sets for a landed supplier, no more: the
// supplier id (when none is set), the maker's name when the batch has none, and the manufacturing licence
// only beside the same maker (no name, or the supplier's, case ignored), so a printed name or licence
// stands. The wait ends. It is a no-op, never an error, for any other key and for a batch no key waits on
// (made by hand, already linked, or whose maker name a person filled: [Batch.Fill] of the name ends the wait, of the licence alone does not), so a
// redelivered event changes nothing and a hand edit always wins. A change bumps the version and records a
// [FilledEvent] naming what was set, by actorID (empty for LeadKart staff). Reports whether the batch changed.
func (b *Batch) LinkMaker(supplierKey string, maker MakerFacts, actorID memberid.ID, now time.Time) (bool, error) {
	if b.pendingMakerKey == "" || b.pendingMakerKey != supplierKey || maker.Link != MakerLanded {
		return false, nil
	}
	name := strings.TrimSpace(maker.Name)
	licence := strings.TrimSpace(maker.MfgLicence)
	if err := textlimit.Chars(FieldManufacturerName, name, ManufacturerNameMaxLen); err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := textlimit.Chars(FieldManufacturingLicenceNumber, licence, ManufacturingLicenceMax); err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := validateUUID("supplier_id", maker.SupplierID); err != nil {
		return false, err
	}
	var set []string
	sameMaker := b.manufacturerName == "" || strings.EqualFold(b.manufacturerName, name)
	if b.supplierID == "" {
		b.supplierID = maker.SupplierID
		set = append(set, "supplier_id")
	}
	if b.manufacturerName == "" && name != "" {
		b.manufacturerName = name
		set = append(set, FieldManufacturerName)
	}
	if sameMaker && b.manufacturingLicenceNumber == "" && licence != "" {
		b.manufacturingLicenceNumber = licence
		set = append(set, FieldManufacturingLicenceNumber)
	}
	b.pendingMakerKey = ""
	b.version++
	b.updatedAt = now.UTC()
	if len(set) > 0 {
		b.recordEvent(FilledEvent{BatchID: b.id, ProductID: b.productID, TenantID: b.tenantID, ActorID: actorID, Fields: set, At: b.updatedAt})
	}
	return true, nil
}
