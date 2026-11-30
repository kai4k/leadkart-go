// Package supplier owns the [Supplier] aggregate: a company the PCD company buys from, a contract
// manufacturer of finished medicines, a packing-material maker, or anyone else.
//
// A manufacturer carries its drug licence and manufacturing licence; they are stamped on every
// batch it supplies. A supplier is active or inactive, never deleted (ADR 0073); one LIVE GSTIN per
// company (the unique index is the guard, ErrGSTINTaken the answer).
package supplier

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/druglicence"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// ErrInvalid is the sentinel for constructor and mutator invariant violations (HTTP 422).
var ErrInvalid = errors.New("supplier: invalid")

// ErrLicenceRequired is returned for a manufacturer without its drug and manufacturing licence (422).
var ErrLicenceRequired = errors.New("supplier: a manufacturer needs its drug licence and manufacturing licence")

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
	KindPacking      Kind = "packing"
	KindOther        Kind = "other"
)

// IsValid reports whether k is in the closed set.
func (k Kind) IsValid() bool { return k == KindManufacturer || k == KindPacking || k == KindOther }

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
	StateCode        string // required when there is no GSTIN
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
	Actor    membership.ID
	Details  Details
	Now      time.Time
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
	events    []Event
}

// New constructs an active supplier.
func New(in NewInput) (*Supplier, error) {
	if err := validate.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	d, err := normalise(in.Details)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	s := &Supplier{id: in.ID, tenantID: in.TenantID, d: d, active: true, createdAt: now, updatedAt: now, createdBy: in.Actor}
	s.recordEvent(ChangedEvent{SupplierID: s.id, TenantID: s.tenantID, Action: ActionCreated, At: now})
	return s, nil
}

// normalise trims and checks the details and derives what the GSTIN states.
func normalise(d Details) (Details, error) {
	var err error
	if d.Name, err = validate.Text(ErrInvalid, "name", d.Name, MaxNameChars, false); err != nil {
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
		if *f.p, err = validate.Text(ErrInvalid, f.name, *f.p, f.max, true); err != nil {
			return d, err
		}
	}
	if d, err = normaliseIdentity(d); err != nil {
		return d, err
	}
	return normaliseLicences(d)
}

// normaliseIdentity settles the GSTIN, PAN and state code: the GSTIN fixes the state and carries the PAN.
func normaliseIdentity(d Details) (Details, error) {
	d.GSTIN = strings.ToUpper(strings.TrimSpace(d.GSTIN))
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

// normaliseLicences checks the drug licences; a manufacturer must hold both.
func normaliseLicences(d Details) (Details, error) {
	d.DrugLicence = strings.ToUpper(strings.TrimSpace(d.DrugLicence))
	d.MfgLicence = strings.TrimSpace(d.MfgLicence)
	if d.DrugLicence != "" {
		if _, err := druglicence.New(d.DrugLicence); err != nil {
			return d, fmt.Errorf("%w: drug_licence: %w", ErrInvalid, err)
		}
	}
	var err error
	if d.MfgLicence, err = validate.Text(ErrInvalid, "mfg_licence", d.MfgLicence, 100, true); err != nil {
		return d, err
	}
	if d.Kind == KindManufacturer && (d.DrugLicence == "" || d.MfgLicence == "") {
		return d, ErrLicenceRequired
	}
	return d, nil
}

// Update replaces the details with a validated whole.
func (s *Supplier) Update(d Details, now time.Time) error {
	nd, err := normalise(d)
	if err != nil {
		return err
	}
	s.d = nd
	s.touch(now)
	s.recordEvent(ChangedEvent{SupplierID: s.id, TenantID: s.tenantID, Action: ActionUpdated, At: s.updatedAt})
	return nil
}

// Deactivate makes the supplier inactive: it takes no new PO or receipt; its history stays.
func (s *Supplier) Deactivate(now time.Time) error {
	if !s.active {
		return ErrAlreadyInactive
	}
	s.active = false
	s.touch(now)
	s.recordEvent(ChangedEvent{SupplierID: s.id, TenantID: s.tenantID, Action: ActionDeactivated, At: s.updatedAt})
	return nil
}

// Reactivate makes an inactive supplier active again.
func (s *Supplier) Reactivate(now time.Time) error {
	if s.active {
		return ErrAlreadyActive
	}
	s.active = true
	s.touch(now)
	s.recordEvent(ChangedEvent{SupplierID: s.id, TenantID: s.tenantID, Action: ActionReactivated, At: s.updatedAt})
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
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(sn Snapshot) *Supplier {
	return &Supplier{id: sn.ID, tenantID: sn.TenantID, d: sn.Details, active: sn.Active, version: sn.Version,
		createdAt: sn.CreatedAt, updatedAt: sn.UpdatedAt, createdBy: sn.CreatedBy}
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

// CreatedBy returns the member that created the supplier.
func (s *Supplier) CreatedBy() membership.ID { return s.createdBy }

// PullEvents drains the recorded domain events.
func (s *Supplier) PullEvents() []Event {
	out := s.events
	s.events = nil
	return out
}

func (s *Supplier) recordEvent(e Event) { s.events = append(s.events, e) }
