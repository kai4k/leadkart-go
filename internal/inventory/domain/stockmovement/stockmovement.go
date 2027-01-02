// Package stockmovement defines the StockMovement aggregate — the
// append-only ledger row for every stock change on a Batch.
//
// Per BRD §6.5 + ADR 0061: StockMovement is its OWN aggregate (Vernon
// IDDD ch.7 — append-only ledgers warrant their own aggregate lifecycle
// from the thing they observe). Reasons:
//   - Audit-load-bearing: every row must remain immutable post-write
//     for forensics (DPDP / GST / Schedule-X drug-trail).
//   - Different consistency boundary: a movement INSERT runs in the same
//     tx as the parent Batch UPDATE, but the row itself is never
//     mutated again — no UpdateByID, no soft-delete.
//   - Different read pattern: the ledger is queried by (batch_id,
//     occurred_at) for the audit-log view + (tenant_id, occurred_at)
//     for the dashboard, independent of Batch reads.
//
// Tenant-scoped + composite-FK to Batch (same anti-mix-up pattern as
// role_assignments → memberships).
//
// Convention: Quantity is SIGNED:
//   - Inbound: positive
//   - Outbound: negative (Spec.Quantity caller-supplied as negative)
//   - Adjustment: any non-zero (negative for shrinkage; positive for count
//     correction)
//   - Reservation / Release: positive (move batch.quantity_reserved, not
//     quantity_on_hand — the true-hold ledger per ADR 0063 §4)
//
// This convention means SUM(quantity) over Inbound/Outbound/Adjustment
// rows for a batch equals batch.quantity_on_hand, while
// SUM(reservation) − SUM(release) keyed by source_reference is an order's
// outstanding hold — both are reconstructable from the ledger.
package stockmovement

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Field bounds.
const (
	ReasonMinLength    = 1
	ReasonMaxLength    = 500
	SourceReferenceMax = 200
)

// ErrInvalid is the sentinel for invariant violations.
var ErrInvalid = errs.New(errs.KindInvalidInput, "stock_movement", "invalid stock movement")

// ID is the StockMovement primary key.
type ID string

// IsZero reports whether ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// Spec is the wire-stable input to [New]. QuantityOnHandAfter is the
// batch's new quantity_on_hand AFTER applying this movement; the handler
// derives it from the Batch aggregate's state post-ApplyMovement. We
// store it on the row so the ledger UI doesn't have to re-derive on read.
type Spec struct {
	BatchID             batch.ID
	ProductID           product.ID
	TenantID            tenancy.ID
	Type                batch.MovementType
	Quantity            int64
	QuantityOnHandAfter int64
	Reason              string
	ActorMembershipID   memberid.ID
	SourceReference     *string
	// Correctable marks a movement made by hand, which can be reversed once.
	Correctable bool
	// ReversesMovementID is the movement this row takes back.
	ReversesMovementID ID
}

// Movement is the aggregate root — an append-only ledger row.
type Movement struct {
	id                  ID
	batchID             batch.ID
	productID           product.ID
	tenantID            tenancy.ID
	movementType        batch.MovementType
	quantity            int64
	quantityOnHandAfter int64
	reason              string
	actorMembershipID   memberid.ID
	// operatorPersonID is the LeadKart staff person who posted an imported opening stock inside
	// operator scope ([NewImported]); zero otherwise. Exactly one of it and actorMembershipID is set.
	operatorPersonID uuid.UUID
	sourceReference  *string
	occurredAt       time.Time
	correctable      bool
	reversesID       ID
	events           []Event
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

// New constructs a new ledger row. Returns ErrInvalid on invariant
// violation. Emits LoggedEvent on success.
//
// `now` is the explicit timestamp — caller supplies a single `time.Time`
// per operation so all aggregates touched in one handler invocation
// share the same instant (audit consistency). No package-global clock
// dependency per the post-Wave-9 clock-injection refactor.
//
// Invariants:
//   - id + batchID + productID + tenantID + actorMembershipID non-zero
//   - Type is in the closed catalogue (batch.MovementType.IsValid())
//   - Inbound + Reservation + Release: Quantity > 0
//   - Outbound: Quantity < 0 (caller passes negative; ledger convention)
//   - Adjustment: Quantity != 0
//   - QuantityOnHandAfter >= 0
//   - Reason trimmed 1..500
//   - SourceReference, when supplied, <=200 chars
func New(id ID, spec Spec, now time.Time) (*Movement, error) {
	if err := validateUUID("actor_membership_id", spec.ActorMembershipID.String()); err != nil {
		return nil, err
	}
	m, err := build(id, spec, now)
	if err != nil {
		return nil, err
	}
	m.recordEvent(LoggedEvent{
		MovementID:          id,
		BatchID:             spec.BatchID,
		ProductID:           spec.ProductID,
		TenantID:            spec.TenantID,
		Type:                spec.Type,
		Quantity:            spec.Quantity,
		QuantityOnHandAfter: spec.QuantityOnHandAfter,
		ActorMembershipID:   spec.ActorMembershipID,
		SourceReference:     m.sourceReference,
		At:                  m.occurredAt,
	})
	return m, nil
}

// build checks every invariant of a ledger row but its author (the constructors') and builds it,
// recording no event.
//
//nolint:gocyclo,cyclop // straight-line guard cascade per coding-standards "validation = sequential guard list"
func build(id ID, spec Spec, now time.Time) (*Movement, error) {
	for _, f := range []struct{ name, val string }{
		{"id", id.String()}, {"batch_id", spec.BatchID.String()}, {"product_id", spec.ProductID.String()}, {"tenant_id", spec.TenantID.String()},
	} {
		if err := validateUUID(f.name, f.val); err != nil {
			return nil, err
		}
	}
	if !spec.Type.IsValid() {
		return nil, fmt.Errorf("%w: unknown movement type %q", ErrInvalid, spec.Type)
	}
	if err := validateQuantityForType(spec.Type, spec.Quantity); err != nil {
		return nil, err
	}
	if !spec.ReversesMovementID.IsZero() {
		if err := validateUUID("reverses_movement_id", spec.ReversesMovementID.String()); err != nil {
			return nil, err
		}
		if spec.Correctable {
			return nil, fmt.Errorf("%w: a reversing row cannot be reversed", ErrInvalid)
		}
	} else if spec.Type == batch.MovementReversal {
		return nil, fmt.Errorf("%w: reverses_movement_id required", ErrInvalid)
	}
	if spec.QuantityOnHandAfter < 0 {
		return nil, fmt.Errorf("%w: quantity_on_hand_after must be >= 0 (got %d)", ErrInvalid, spec.QuantityOnHandAfter)
	}
	reason := strings.TrimSpace(spec.Reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: reason required", ErrInvalid)
	}
	// Limits are in CHARACTERS, the unit of the column CHECKs (length()); the
	// same check refuses U+0000, which a text column cannot hold.
	if err := textlimit.Chars("reason", reason, ReasonMaxLength); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	var sr *string
	if spec.SourceReference != nil {
		ref := strings.TrimSpace(*spec.SourceReference)
		if err := textlimit.Chars("source_reference", ref, SourceReferenceMax); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if ref != "" {
			sr = &ref
		}
	}
	now = now.UTC()
	return &Movement{
		id:                  id,
		batchID:             spec.BatchID,
		productID:           spec.ProductID,
		tenantID:            spec.TenantID,
		movementType:        spec.Type,
		quantity:            spec.Quantity,
		quantityOnHandAfter: spec.QuantityOnHandAfter,
		reason:              reason,
		actorMembershipID:   spec.ActorMembershipID,
		sourceReference:     sr,
		occurredAt:          now,
		correctable:         spec.Correctable,
		reversesID:          spec.ReversesMovementID,
	}, nil
}

// validateQuantityForType enforces the SIGNED-quantity convention per
// movement type. Encoded once here so the handler + adapter don't
// re-derive it.
func validateQuantityForType(mt batch.MovementType, q int64) error {
	switch mt {
	case batch.MovementInbound, batch.MovementReservation, batch.MovementRelease,
		batch.MovementQuarantine, batch.MovementReleaseQuarantine, batch.MovementRebatchIn,
		batch.MovementCustomerReturn, batch.MovementCustomerReturnQuarantine, batch.MovementMakerReturnReversal:
		if q <= 0 {
			return fmt.Errorf("%w: %s quantity must be > 0 (got %d)", ErrInvalid, mt, q)
		}
	case batch.MovementOutbound, batch.MovementWriteOff, batch.MovementReturnToMaker, batch.MovementPurchaseReversal, batch.MovementRebatchOut,
		batch.MovementCustomerReturnReversal, batch.MovementCustomerReturnQuarantineReversal:
		if q >= 0 {
			return fmt.Errorf("%w: %s quantity must be < 0 (got %d)", ErrInvalid, mt, q)
		}
	case batch.MovementAdjustment, batch.MovementReversal:
		if q == 0 {
			return fmt.Errorf("%w: %s quantity must be non-zero", ErrInvalid, mt)
		}
	default:
		return fmt.Errorf("%w: unknown movement type %q", ErrInvalid, mt)
	}
	return nil
}

// ----- Getters --------------------------------------------------------------

// ID returns the movement's primary key.
func (m *Movement) ID() ID { return m.id }

// BatchID returns the FK to the affected batch.
func (m *Movement) BatchID() batch.ID { return m.batchID }

// ProductID returns the FK to the parent product (denormalised for ledger reads).
func (m *Movement) ProductID() product.ID { return m.productID }

// TenantID returns the FK to the tenant.
func (m *Movement) TenantID() tenancy.ID { return m.tenantID }

// Type returns the movement classifier.
func (m *Movement) Type() batch.MovementType { return m.movementType }

// Quantity returns the signed delta (per SIGNED-convention; see package doc).
func (m *Movement) Quantity() int64 { return m.quantity }

// QuantityOnHandAfter returns the batch.quantity_on_hand AFTER applying
// this movement (snapshot for ledger views without re-query).
func (m *Movement) QuantityOnHandAfter() int64 { return m.quantityOnHandAfter }

// Reason returns the human-readable reason / note.
func (m *Movement) Reason() string { return m.reason }

// ActorMembershipID returns the membership that initiated the movement.
func (m *Movement) ActorMembershipID() memberid.ID { return m.actorMembershipID }

// OperatorPersonID returns the LeadKart staff person who posted the movement inside operator scope
// (an imported opening stock, [NewImported]); zero when a member did.
func (m *Movement) OperatorPersonID() uuid.UUID { return m.operatorPersonID }

// SourceReference returns the optional opaque identifier linking the
// movement to an external source (future OrderID, PurchaseOrderID,
// manual-adjustment ticket id). Nil when none.
func (m *Movement) SourceReference() *string { return m.sourceReference }

// OccurredAt returns the timestamp the movement was logged.
func (m *Movement) OccurredAt() time.Time { return m.occurredAt }

// ReversesMovementID returns the movement this row takes back; zero when none.
func (m *Movement) ReversesMovementID() ID { return m.reversesID }

// Correctable reports a movement made by hand.
func (m *Movement) Correctable() bool { return m.correctable }

// CheckReversible refuses a movement that a document or an order wrote; it is corrected there.
func (m *Movement) CheckReversible() error {
	if !m.correctable {
		return ErrNotReversible
	}
	return nil
}

// ----- Persistence DTO ------------------------------------------------------

// Snapshot is the persistence-layer projection.
type Snapshot struct {
	ID                  ID
	BatchID             batch.ID
	ProductID           product.ID
	TenantID            tenancy.ID
	Type                batch.MovementType
	Quantity            int64
	QuantityOnHandAfter int64
	Reason              string
	ActorMembershipID   memberid.ID
	// OperatorPersonID is zero unless LeadKart staff posted the movement ([NewImported]).
	OperatorPersonID   uuid.UUID
	SourceReference    *string
	OccurredAt         time.Time
	Correctable        bool
	ReversesMovementID ID
}

// UnmarshalFromDB re-hydrates from persistence. Repository-only.
// Does NOT re-validate. Does NOT emit events.
func UnmarshalFromDB(s Snapshot) *Movement {
	return &Movement{
		id:                  s.ID,
		batchID:             s.BatchID,
		productID:           s.ProductID,
		tenantID:            s.TenantID,
		movementType:        s.Type,
		quantity:            s.Quantity,
		quantityOnHandAfter: s.QuantityOnHandAfter,
		reason:              s.Reason,
		actorMembershipID:   s.ActorMembershipID,
		operatorPersonID:    s.OperatorPersonID,
		sourceReference:     s.SourceReference,
		occurredAt:          s.OccurredAt.UTC(),
		correctable:         s.Correctable,
		reversesID:          s.ReversesMovementID,
	}
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains the recorded events.
func (m *Movement) PullEvents() []Event {
	if len(m.events) == 0 {
		return nil
	}
	out := m.events
	m.events = nil
	return out
}

func (m *Movement) recordEvent(e Event) {
	m.events = append(m.events, e)
}

// ----- Listing --------------------------------------------------------------

// ListFilter narrows the per-batch ledger read endpoint
// (GET /v1/inventory/batches/{id}/movements?type=).
type ListFilter struct {
	// Type, when non-empty, restricts to movements of that type.
	Type batch.MovementType
}

// IsValid validates the filter shape. Empty Type means "all types"
// (no filter); a non-empty Type must be in the closed catalogue.
func (f ListFilter) IsValid() bool {
	if f.Type == "" {
		return true
	}
	return f.Type.IsValid()
}

// PageRequest is a tiny ergonomic struct for ListByBatchPage signatures.
// Kept here so the [Reader] signature line stays readable.
type PageRequest struct {
	Filter   ListFilter
	Cursor   pagination.Cursor
	PageSize int
}
