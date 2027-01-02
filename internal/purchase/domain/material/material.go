// Package material owns the [Material] aggregate: packing material (cartons, foils, labels) kept as
// stock by quantity. It has no batch; Inventory's batch rules are for medicines. Every change of the
// quantity writes one append-only ledger [Movement] in the same transaction as the row.
//
// Quantity never goes below zero: a job-work challan cannot send out what is not on hand.
package material

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
var ErrInvalid = errors.New("material: invalid")

// ErrInsufficientStock — an issue larger than the quantity on hand (409).
var ErrInsufficientStock = errors.New("material: insufficient stock")

// ErrInactive — an inactive material takes no new stock movement (422).
var ErrInactive = errors.New("material: inactive")

// ErrAlreadyActive and ErrAlreadyInactive refuse a no-op status change (409).
var (
	ErrAlreadyActive   = errors.New("material: already active")
	ErrAlreadyInactive = errors.New("material: already inactive")
)

// Field bounds mirror the CHECK constraints of purchase.materials.
const (
	MaxNameChars = 200
	MaxUnitChars = 20
	MaxHSNChars  = 8
)

// ID is the material primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// MovementKind says why the quantity moved.
type MovementKind string

// The closed set of ledger kinds; they match the CHECK of purchase.material_movements.kind.
const (
	MovementReceipt    MovementKind = "receipt"
	MovementJobWorkOut MovementKind = "job_work_out"
	MovementJobWorkIn  MovementKind = "job_work_in"
	MovementAdjustment MovementKind = "adjustment"
	// MovementReceiptReversal takes a cancelled goods receipt's material back out.
	MovementReceiptReversal MovementKind = "receipt_reversal"
	// MovementReceiptReversalUndone puts it back when the cancellation was refused.
	MovementReceiptReversalUndone MovementKind = "receipt_reversal_undone"
	// MovementJobWorkOutUndone puts a cancelled challan's material back.
	MovementJobWorkOutUndone MovementKind = "job_work_out_undone"
	// MovementJobWorkInUndone takes a cancelled job-work receipt's material back out.
	MovementJobWorkInUndone MovementKind = "job_work_in_undone"
)

// Details are the editable facts of a material.
type Details struct {
	Name         string
	Unit         string
	HSN          string
	GSTRateBps   int
	ReorderLevel int64
}

// Movement is one ledger row waiting to be written: Quantity is signed.
type Movement struct {
	Kind        MovementKind
	Quantity    int64
	OnHandAfter int64
	Reference   string
	Actor       memberid.ID
	OccurredAt  time.Time
	MovementID  string
}

// Material is the aggregate root.
type Material struct {
	id        ID
	tenantID  tenancy.ID
	d         Details
	nameKey   string
	onHand    int64
	active    bool
	version   int64
	createdAt time.Time
	updatedAt time.Time
	createdBy memberid.ID
	events    []Event
	pending   []Movement
}

// NewInput is the constructor input.
type NewInput struct {
	ID       ID
	TenantID tenancy.ID
	Actor    memberid.ID
	Details  Details
	Now      time.Time
}

// NameKey is the lower-cased name the unique index compares.
func NameKey(name string) string { return strings.ToLower(strings.Join(strings.Fields(name), " ")) }

func normalise(d Details) (Details, error) {
	var err error
	if d.Name, err = fieldcheck.Text(ErrInvalid, "name", d.Name, MaxNameChars, false); err != nil {
		return d, err
	}
	if d.Unit, err = fieldcheck.Text(ErrInvalid, "unit", d.Unit, MaxUnitChars, false); err != nil {
		return d, err
	}
	if d.HSN, err = fieldcheck.Text(ErrInvalid, "hsn", d.HSN, MaxHSNChars, true); err != nil {
		return d, err
	}
	if !commercepolicy.IsGSTSlab(d.GSTRateBps) {
		return d, fmt.Errorf("%w: gst_rate_bps must be a GST slab %v", ErrInvalid, commercepolicy.GSTSlabsBps())
	}
	if err := validate.NonNegative(ErrInvalid, "reorder_level", d.ReorderLevel); err != nil {
		return d, err
	}
	return d, nil
}

// New constructs an active material with nothing on hand.
func New(in NewInput) (*Material, error) {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	d, err := normalise(in.Details)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	m := &Material{id: in.ID, tenantID: in.TenantID, d: d, nameKey: NameKey(d.Name), active: true, createdAt: now, updatedAt: now, createdBy: in.Actor}
	m.recordEvent(Registered{MaterialID: m.id, TenantID: m.tenantID, At: now})
	return m, nil
}

// Update replaces the details with a validated whole.
func (m *Material) Update(d Details, now time.Time) error {
	nd, err := normalise(d)
	if err != nil {
		return err
	}
	m.d, m.nameKey = nd, NameKey(nd.Name)
	m.touch(now)
	m.recordEvent(Updated{MaterialID: m.id, TenantID: m.tenantID, At: m.updatedAt})
	return nil
}

// Deactivate stops the material taking new stock movements; its ledger stays.
func (m *Material) Deactivate(now time.Time) error {
	if !m.active {
		return ErrAlreadyInactive
	}
	m.active = false
	m.touch(now)
	m.recordEvent(Deactivated{MaterialID: m.id, TenantID: m.tenantID, At: m.updatedAt})
	return nil
}

// Reactivate makes an inactive material active again.
func (m *Material) Reactivate(now time.Time) error {
	if m.active {
		return ErrAlreadyActive
	}
	m.active = true
	m.touch(now)
	m.recordEvent(Reactivated{MaterialID: m.id, TenantID: m.tenantID, At: m.updatedAt})
	return nil
}

// Apply moves the quantity by signed qty (positive in, negative out) and queues the ledger row.
// A receipt and a job-work return add; a job-work send removes; an adjustment goes either way.
func (m *Material) Apply(kind MovementKind, qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if !m.active {
		return ErrInactive
	}
	return m.apply(kind, qty, reference, actor, movementID, now)
}

// ApplyPostedReceipt adds the units of a goods receipt that was accepted while the material was active: a
// receipt only, positive, with no active check, because a pending receipt confirmed after the material was
// deactivated must still complete (nothing may refuse a step Inventory already took, design X4E §3). The
// material stays inactive.
func (m *Material) ApplyPostedReceipt(qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if qty <= 0 {
		return fmt.Errorf("%w: a posted receipt adds a positive quantity (got %d)", ErrInvalid, qty)
	}
	return m.apply(MovementReceipt, qty, reference, actor, movementID, now)
}

// ReverseReceipt takes the units of a cancelled goods receipt back out. There is no active check: the
// material may have been deactivated since it came in.
func (m *Material) ReverseReceipt(qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if qty <= 0 {
		return fmt.Errorf("%w: a reversal takes a positive quantity (got %d)", ErrInvalid, qty)
	}
	return m.apply(MovementReceiptReversal, -qty, reference, actor, movementID, now)
}

// UndoReceiptReversal puts back what [Material.ReverseReceipt] took, when the cancellation was refused.
func (m *Material) UndoReceiptReversal(qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if qty <= 0 {
		return fmt.Errorf("%w: an undo adds a positive quantity (got %d)", ErrInvalid, qty)
	}
	return m.apply(MovementReceiptReversalUndone, qty, reference, actor, movementID, now)
}

// UndoJobWorkOut puts back the material of a cancelled job-work challan. There is no active check.
func (m *Material) UndoJobWorkOut(qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if qty <= 0 {
		return fmt.Errorf("%w: an undo adds a positive quantity (got %d)", ErrInvalid, qty)
	}
	return m.apply(MovementJobWorkOutUndone, qty, reference, actor, movementID, now)
}

// UndoJobWorkIn takes the material of a cancelled job-work receipt back out. There is no active check.
func (m *Material) UndoJobWorkIn(qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if qty <= 0 {
		return fmt.Errorf("%w: a reversal takes a positive quantity (got %d)", ErrInvalid, qty)
	}
	return m.apply(MovementJobWorkInUndone, -qty, reference, actor, movementID, now)
}

func (m *Material) apply(kind MovementKind, qty int64, reference string, actor memberid.ID, movementID string, now time.Time) error {
	if qty == 0 {
		return fmt.Errorf("%w: quantity must be non-zero", ErrInvalid)
	}
	if err := checkDirection(kind, qty); err != nil {
		return err
	}
	if m.onHand+qty < 0 {
		return fmt.Errorf("%w: %d on hand, %d asked", ErrInsufficientStock, m.onHand, -qty)
	}
	ref, err := fieldcheck.Text(ErrInvalid, "reference", reference, 200, true)
	if err != nil {
		return err
	}
	m.onHand += qty
	m.touch(now)
	m.pending = append(m.pending, Movement{Kind: kind, Quantity: qty, OnHandAfter: m.onHand, Reference: ref,
		Actor: actor, OccurredAt: m.updatedAt, MovementID: movementID})
	m.recordEvent(StockMoved{MaterialID: m.id, TenantID: m.tenantID, At: m.updatedAt})
	return nil
}

func checkDirection(kind MovementKind, qty int64) error {
	switch kind {
	case MovementReceipt, MovementJobWorkIn, MovementReceiptReversalUndone, MovementJobWorkOutUndone:
		if qty < 0 {
			return fmt.Errorf("%w: a %s adds stock", ErrInvalid, kind)
		}
	case MovementReceiptReversal, MovementJobWorkInUndone:
		if qty > 0 {
			return fmt.Errorf("%w: a %s removes stock", ErrInvalid, kind)
		}
	case MovementJobWorkOut:
		if qty > 0 {
			return fmt.Errorf("%w: a job-work send removes stock", ErrInvalid)
		}
	case MovementAdjustment:
	default:
		return fmt.Errorf("%w: movement kind %q unknown", ErrInvalid, kind)
	}
	return nil
}

func (m *Material) touch(now time.Time) {
	m.version++
	m.updatedAt = now.UTC()
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID        ID
	TenantID  tenancy.ID
	Details   Details
	OnHand    int64
	Active    bool
	Version   int64
	CreatedAt time.Time
	UpdatedAt time.Time
	CreatedBy memberid.ID
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Material {
	return &Material{id: s.ID, tenantID: s.TenantID, d: s.Details, nameKey: NameKey(s.Details.Name), onHand: s.OnHand,
		active: s.Active, version: s.Version, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy}
}

// CreatedBy returns the member that created the material.
func (m *Material) CreatedBy() memberid.ID { return m.createdBy }

// ID returns the primary key.
func (m *Material) ID() ID { return m.id }

// TenantID returns the owning company.
func (m *Material) TenantID() tenancy.ID { return m.tenantID }

// Details returns the editable facts.
func (m *Material) Details() Details { return m.d }

// NameKey returns the unique-index key of the name.
func (m *Material) NameKey() string { return m.nameKey }

// OnHand is the quantity in stock.
func (m *Material) OnHand() int64 { return m.onHand }

// IsActive reports whether the material takes new movements.
func (m *Material) IsActive() bool { return m.active }

// Version is the optimistic-concurrency token.
func (m *Material) Version() int64 { return m.version }

// CreatedAt returns the creation instant.
func (m *Material) CreatedAt() time.Time { return m.createdAt }

// UpdatedAt returns the last change.
func (m *Material) UpdatedAt() time.Time { return m.updatedAt }

// PullMovements drains the ledger rows queued since the last pull.
func (m *Material) PullMovements() []Movement {
	out := m.pending
	m.pending = nil
	return out
}

// PullEvents drains the recorded domain events.
func (m *Material) PullEvents() []Event {
	out := m.events
	m.events = nil
	return out
}

func (m *Material) recordEvent(e Event) { m.events = append(m.events, e) }
