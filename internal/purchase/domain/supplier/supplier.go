// Package supplier owns the [Supplier] aggregate: a company the PCD company buys from, a contract
// manufacturer of finished medicines, a trading supplier, a packing-material maker, or anyone else.
//
// A manufacturer carries its drug licence and manufacturing licence; they are stamped on every
// batch it supplies. One entered by hand holds both; one a workbook import created may miss them
// ([Supplier.MissingFields] names them). A supplier is active or inactive, never deleted (ADR 0073);
// one LIVE GSTIN per company (the unique index is the guard, ErrGSTINTaken the answer).
package supplier

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/druglicence"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for constructor and mutator invariant violations (HTTP 422).
var ErrInvalid = errors.New("supplier: invalid")

// ErrLicenceRequired matches the refusal of a supplier made or edited by hand without a licence its kind
// needs (a manufacturer its drug and manufacturing licence, a trading supplier its drug licence); it is
// returned as a [*LicenceRequiredError].
var ErrLicenceRequired = errors.New("supplier: a licence the kind needs is missing (a manufacturer: drug and manufacturing; a trading supplier: drug)")

// LicenceRequiredError is the [ErrLicenceRequired] refusal naming every licence missing (the request
// members drug_licence, mfg_licence, in [GapFields] order), so the answer keys each field.
type LicenceRequiredError struct{ Fields []string }

func (e *LicenceRequiredError) Error() string {
	return ErrLicenceRequired.Error() + ": " + strings.Join(e.Fields, ", ")
}

// Is makes errors.Is(err, ErrLicenceRequired) true.
func (e *LicenceRequiredError) Is(target error) bool { return target == ErrLicenceRequired }

// ErrAlreadyActive and ErrAlreadyInactive refuse a no-op status change (409).
var (
	ErrAlreadyActive   = errors.New("supplier: already active")
	ErrAlreadyInactive = errors.New("supplier: already inactive")
)

// Field bounds mirror the CHECK constraints of purchase.suppliers.
const (
	MaxNameChars    = 200
	MaxAddressChars = 500
	MaxPhoneChars   = 30
	MaxEmailChars   = 200
	MaxUdyamChars   = 30
	MaxTermsDays    = 365
)

// ID is the supplier primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// IsZero reports whether the ID is unset.
func (i ID) IsZero() bool { return i == "" }

// Kind classifies a supplier.
type Kind string

// The closed set of supplier kinds.
const (
	KindManufacturer Kind = "manufacturer"
	// KindSupplier is a trading supplier (trader, wholesaler): it sells finished goods it did not make
	// under its wholesale drug licence, and holds no manufacturing licence.
	KindSupplier Kind = "supplier"
	KindPacking  Kind = "packing"
	KindOther    Kind = "other"
)

// IsValid reports whether k is in the closed set.
func (k Kind) IsValid() bool {
	return k == KindManufacturer || k == KindSupplier || k == KindPacking || k == KindOther
}

// MSMECategory is the Udyam category of a micro, small or medium supplier ("" when not registered).
type MSMECategory string

// The closed set of Udyam categories.
const (
	MSMENone   MSMECategory = ""
	MSMEMicro  MSMECategory = "micro"
	MSMESmall  MSMECategory = "small"
	MSMEMedium MSMECategory = "medium"
)

// IsValid reports whether c is in the closed set.
func (c MSMECategory) IsValid() bool {
	return c == MSMENone || c == MSMEMicro || c == MSMESmall || c == MSMEMedium
}

// DueDateCapped reports whether the MSMED Act s.15 45-day payment cap applies (micro and small).
func (c MSMECategory) DueDateCapped() bool { return c == MSMEMicro || c == MSMESmall }

// Details are the editable facts of a supplier; New and Update validate the whole set.
type Details struct {
	Name             string
	Kind             Kind
	GSTIN            string // optional; it fixes the state code
	PAN              string // optional; read from the GSTIN when that is given
	StateCode        string // required when there is no GSTIN; an imported supplier may miss it ([FieldState])
	Address          string
	Phone            string
	Email            string
	PaymentTermsDays int
	MSMEUdyam        string
	MSMECategory     MSMECategory
	DrugLicence      string
	MfgLicence       string
}

// NewInput is the constructor input.
type NewInput struct {
	ID       ID
	TenantID tenant.ID
	// Actor is the member who created the supplier. An import run by LeadKart staff inside operator
	// scope has none (ADR 0080, preflight H1): Actor is then empty and Operator names the staff person.
	// [New] takes a member only; [NewImported] exactly one of the two.
	Actor    membership.ID
	Operator uuid.UUID
	Details  Details
	Now      time.Time
	// Inactive starts the supplier inactive: an import row whose Status is Inactive ([NewImported] only;
	// a supplier made by hand starts active, and [New] refuses it).
	Inactive bool
}

// Supplier is the aggregate root.
type Supplier struct {
	id        ID
	tenantID  tenant.ID
	d         Details
	active    bool
	version   int64
	createdAt time.Time
	updatedAt time.Time
	createdBy membership.ID
	// operatorPersonID is the LeadKart staff person who imported the supplier inside operator scope;
	// uuid.Nil otherwise (then createdBy is set).
	operatorPersonID uuid.UUID
	// origin is the import and the row key a workbook import landed the supplier under; nil for one made by hand.
	origin *bulkimport.Origin
	events []Event
}

// New constructs an active supplier a member entered by hand: it holds every licence its kind needs
// (a manufacturer both, a trading supplier its drug licence).
func New(in NewInput) (*Supplier, error) {
	if err := validateIDs(in); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if in.Operator != uuid.Nil {
		return nil, fmt.Errorf("%w: a supplier made by hand has a member author, never an operator", ErrInvalid)
	}
	if in.Inactive {
		return nil, fmt.Errorf("%w: a supplier made by hand starts active", ErrInvalid)
	}
	d, err := normalise(in.Details, nil)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	s := &Supplier{id: in.ID, tenantID: in.TenantID, d: d, active: true, createdAt: now, updatedAt: now, createdBy: in.Actor}
	s.record(Registered{SupplierID: s.id, TenantID: s.tenantID, Source: SourceManual, Kind: d.Kind, At: now})
	return s, nil
}

// validateIDs checks the supplier and company ids every constructor takes.
func validateIDs(in NewInput) error {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return err
	}
	return fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String())
}

// NewImported constructs a supplier a workbook import created from the row keyed origin.SourceKey, active
// unless in.Inactive (the row's Status). It keeps every rule of [New] but one: it may come without its
// state (neither a GSTIN nor a State, owner 2026-12-14) and without the licences its kind needs, and
// [Supplier.MissingFields] names them. A state code that is not one is still refused. It records [Registered] from the import, as [New] records it from
// a member; the adapter batches a chunk's into one integration event. Its author is exactly one of
// in.Actor and in.Operator ([completeness.CheckAuthor], preflight H1). Returns [ErrInvalid] (wrapped)
// on violation.
func NewImported(in NewInput, origin bulkimport.Origin) (*Supplier, error) {
	if err := validateIDs(in); err != nil {
		return nil, err
	}
	if err := completeness.CheckAuthor(in.Actor.String(), in.Operator); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	d, err := normalise(in.Details, everyGap())
	if err != nil {
		return nil, err
	}
	if _, err := bulkimport.NewOrigin(origin.ImportID, origin.SourceKey); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	now := in.Now.UTC()
	s := &Supplier{id: in.ID, tenantID: in.TenantID, d: d, active: !in.Inactive, createdAt: now, updatedAt: now,
		createdBy: in.Actor, operatorPersonID: in.Operator, origin: &origin}
	recorded := origin // the event holds its own copy: the aggregate's provenance is not reachable through it
	s.record(Registered{SupplierID: s.id, TenantID: s.tenantID, Source: SourceImport, Origin: &recorded, Kind: d.Kind, At: now})
	return s, nil
}

// gapsMayMiss names the gap fields (the state, the licences a kind holds) that may stay missing: none
// on [New], every one on [NewImported], today's gaps on [Supplier.Update].
type gapsMayMiss map[string]bool

func everyGap() gapsMayMiss {
	all := gapsMayMiss{}
	for _, f := range GapFields() {
		all[f] = true
	}
	return all
}

// normalise trims and checks the details and derives what the GSTIN states; mayMiss names the
// gaps (the state, the licences the kind needs) that may be missing.
func normalise(d Details, mayMiss gapsMayMiss) (Details, error) {
	var err error
	if d.Name, err = fieldcheck.Text(ErrInvalid, "name", d.Name, MaxNameChars, false); err != nil {
		return d, err
	}
	if !d.Kind.IsValid() {
		return d, fmt.Errorf("%w: kind %q unknown", ErrInvalid, d.Kind)
	}
	if !d.MSMECategory.IsValid() {
		return d, fmt.Errorf("%w: msme_category %q unknown", ErrInvalid, d.MSMECategory)
	}
	if d.PaymentTermsDays < 0 || d.PaymentTermsDays > MaxTermsDays {
		return d, fmt.Errorf("%w: payment_terms_days must be 0..%d", ErrInvalid, MaxTermsDays)
	}
	for _, f := range []struct {
		name string
		p    *string
		max  int
	}{{"address", &d.Address, MaxAddressChars}, {"phone", &d.Phone, MaxPhoneChars}, {"email", &d.Email, MaxEmailChars}, {"msme_udyam", &d.MSMEUdyam, MaxUdyamChars}} {
		if *f.p, err = fieldcheck.Text(ErrInvalid, f.name, *f.p, f.max, true); err != nil {
			return d, err
		}
	}
	if d, err = normaliseIdentity(d, mayMiss[FieldState]); err != nil {
		return d, err
	}
	return normaliseLicences(d, mayMiss)
}

// NormaliseGSTIN is the GSTIN as a supplier keeps it (trimmed, upper case): the one place the form is decided.
func NormaliseGSTIN(g string) string { return strings.ToUpper(strings.TrimSpace(g)) }

// normaliseIdentity settles the GSTIN, PAN and state code: the GSTIN fixes the state and carries the PAN.
// Without a GSTIN the state code is required, unless stateMayMiss (it is then a gap when empty).
func normaliseIdentity(d Details, stateMayMiss bool) (Details, error) {
	d.GSTIN = NormaliseGSTIN(d.GSTIN)
	d.PAN = strings.ToUpper(strings.TrimSpace(d.PAN))
	d.StateCode = strings.TrimSpace(d.StateCode)
	if d.GSTIN != "" {
		g, err := gst.New(d.GSTIN)
		if err != nil {
			return d, fmt.Errorf("%w: gstin: %w", ErrInvalid, err)
		}
		state := fmt.Sprintf("%02d", g.StateCode())
		if d.StateCode != "" && d.StateCode != state {
			return d, fmt.Errorf("%w: state_code %s does not match the GSTIN's state %s", ErrInvalid, d.StateCode, state)
		}
		d.StateCode = state
		if d.PAN != "" && d.PAN != g.PAN() {
			return d, fmt.Errorf("%w: pan does not match the GSTIN", ErrInvalid)
		}
		d.PAN = g.PAN()
	}
	if d.PAN != "" {
		if _, err := pan.New(d.PAN); err != nil {
			return d, fmt.Errorf("%w: pan: %w", ErrInvalid, err)
		}
	}
	if d.StateCode == "" && stateMayMiss {
		return d, nil
	}
	if !knownStateCode(d.StateCode) {
		return d, fmt.Errorf("%w: a GSTIN or a known state_code is required", ErrInvalid)
	}
	return d, nil
}

// knownStateCode reports whether code is a GST state code: 01 to 38 (states and union territories) or
// 96 to 99 (special jurisdictions, other territory, foreign), as the GSTIN structure allows.
func knownStateCode(code string) bool {
	if len(code) != 2 || code[0] < '0' || code[0] > '9' || code[1] < '0' || code[1] > '9' {
		return false
	}
	n := int(code[0]-'0')*10 + int(code[1]-'0')
	return (n >= 1 && n <= 38) || (n >= 96 && n <= 99)
}

// normaliseLicences checks the drug licences: a supplier holds the ones its kind needs, by the one
// per-kind rule its gaps are judged on ([Presence.MissingFields]), but the ones mayMiss names.
func normaliseLicences(d Details, mayMiss gapsMayMiss) (Details, error) {
	d.DrugLicence = strings.ToUpper(strings.TrimSpace(d.DrugLicence))
	d.MfgLicence = strings.TrimSpace(d.MfgLicence)
	if d.DrugLicence != "" {
		if _, err := druglicence.New(d.DrugLicence); err != nil {
			return d, fmt.Errorf("%w: drug_licence: %w", ErrInvalid, err)
		}
	}
	var err error
	if d.MfgLicence, err = fieldcheck.Text(ErrInvalid, FieldMfgLicence, d.MfgLicence, MaxMfgLicenceChars, true); err != nil {
		return d, err
	}
	var refused []string
	for _, g := range presenceOf(d).licenceGaps() {
		if !mayMiss[g.Field] {
			refused = append(refused, g.Field)
		}
	}
	if refused != nil {
		return d, &LicenceRequiredError{Fields: refused}
	}
	return d, nil
}

// Update replaces the details with a validated whole. A state or a licence that is a gap today (an
// imported supplier's, [Supplier.MissingFields]) may stay missing, so a gap never blocks editing the
// other details (Ruling 12); a state or a licence the supplier holds is never cleared, and a supplier
// whose new kind needs a licence it never needed brings it, as [New].
func (s *Supplier) Update(d Details, now time.Time) error {
	stillMissing := gapsMayMiss{}
	for _, g := range s.MissingFields() {
		stillMissing[g.Field] = true
	}
	nd, err := normalise(d, stillMissing)
	if err != nil {
		return err
	}
	s.d = nd
	s.touch(now)
	s.recordEvent(Updated{SupplierID: s.id, TenantID: s.tenantID, At: s.updatedAt})
	return nil
}

// Deactivate makes the supplier inactive: it takes no new PO or receipt; its history stays.
func (s *Supplier) Deactivate(now time.Time) error {
	if !s.active {
		return ErrAlreadyInactive
	}
	s.active = false
	s.touch(now)
	s.recordEvent(Deactivated{SupplierID: s.id, TenantID: s.tenantID, At: s.updatedAt})
	return nil
}

// Reactivate makes an inactive supplier active again.
func (s *Supplier) Reactivate(now time.Time) error {
	if s.active {
		return ErrAlreadyActive
	}
	s.active = true
	s.touch(now)
	s.recordEvent(Reactivated{SupplierID: s.id, TenantID: s.tenantID, At: s.updatedAt})
	return nil
}

func (s *Supplier) touch(now time.Time) {
	s.version++
	s.updatedAt = now.UTC()
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID        ID
	TenantID  tenant.ID
	Details   Details
	Active    bool
	Version   int64
	CreatedAt time.Time
	UpdatedAt time.Time
	CreatedBy membership.ID
	// OperatorPersonID is the LeadKart staff person who imported the supplier; uuid.Nil otherwise.
	OperatorPersonID uuid.UUID
	// Origin is the import and key the supplier landed under; nil for one made by hand.
	Origin *bulkimport.Origin
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(sn Snapshot) *Supplier {
	return &Supplier{id: sn.ID, tenantID: sn.TenantID, d: sn.Details, active: sn.Active, version: sn.Version,
		createdAt: sn.CreatedAt, updatedAt: sn.UpdatedAt, createdBy: sn.CreatedBy, operatorPersonID: sn.OperatorPersonID, origin: sn.Origin}
}

// ID returns the primary key.
func (s *Supplier) ID() ID { return s.id }

// TenantID returns the owning company.
func (s *Supplier) TenantID() tenant.ID { return s.tenantID }

// Details returns the editable facts.
func (s *Supplier) Details() Details { return s.d }

// IsActive reports whether the supplier takes new documents.
func (s *Supplier) IsActive() bool { return s.active }

// Version is the optimistic-concurrency token.
func (s *Supplier) Version() int64 { return s.version }

// CreatedAt returns the creation instant.
func (s *Supplier) CreatedAt() time.Time { return s.createdAt }

// UpdatedAt returns the last change.
func (s *Supplier) UpdatedAt() time.Time { return s.updatedAt }

// CreatedBy returns the member that created the supplier; empty when LeadKart staff imported it.
func (s *Supplier) CreatedBy() membership.ID { return s.createdBy }

// OperatorPersonID returns the LeadKart staff person who imported the supplier inside operator scope;
// uuid.Nil when a member created it.
func (s *Supplier) OperatorPersonID() uuid.UUID { return s.operatorPersonID }

// Origin returns the import and the row key the supplier landed under; nil for one made by hand.
func (s *Supplier) Origin() *bulkimport.Origin { return copyOrigin(s.origin) }

// copyOrigin is a copy of o, so a caller cannot change the provenance a record keeps; nil stays nil.
func copyOrigin(o *bulkimport.Origin) *bulkimport.Origin {
	if o == nil {
		return nil
	}
	c := *o
	return &c
}

// PullEvents drains the recorded domain events.
func (s *Supplier) PullEvents() []Event {
	out := s.events
	s.events = nil
	return out
}

func (s *Supplier) recordEvent(e Event) { s.events = append(s.events, e) }

// record is [Supplier.recordEvent] under the name TestArch_ImportableAggregatesRecordRegistered looks
// for in a factory (record(Registered{…})); TestArch_MutatorsEmitEventsOnStateChange looks for
// recordEvent in a mutator. Both gates are binding, so the aggregate answers to both names.
func (s *Supplier) record(e Event) { s.recordEvent(e) }
