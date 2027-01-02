// Package consignmentnote owns the [ConsignmentNote] aggregate — the
// transport document that travels with goods from warehouse to
// consignee. Per BRD §6.6 (formal) + §4.8 (informal "builty").
//
// Lifecycle:
//
//	pending → dispatching → dispatched → in_transit → delivered | failed
//	              ↘ dispatch_failed (a new attempt returns it to dispatching)
//
// Created by a subscriber on `orders.order_packed.v1` (warehouse
// flips Order to packed; Dispatch creates a pending ConsignmentNote
// slot). Carrier-webhook updates flip the status; the terminal-success
// path publishes `dispatch.consignment_delivered.v1` so the Orders
// module's subscriber can transition Order to delivered (ADR 0063 §4
// fulfillment saga).
//
// Cross-module reference discipline (ADR 0001 modular monolith):
// OrderID is a STRING-typed alias, NOT an import of
// `internal/orders/domain/order`. The wire-stable UUID is the
// inter-module contract; the Order aggregate's invariants are NOT
// re-entered into Dispatch. At the DB layer both order_id and
// customer_lead_id are plain uuids, never FKs into another module's schema.
package consignmentnote

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// Limits mirroring the CHECK constraints on dispatch.consignment_notes, in
// characters (carrier_name's 200 lives with the pack rules in common/parcel).
const (
	MaxDocketNumberChars  = 100
	MaxFailureReasonChars = 1000
)

// ErrInvalid is the sentinel for ctor / mutator invariant violations.
// Map to HTTP 422.
var ErrInvalid = errors.New("consignmentnote: invalid")

// ErrInvalidTransition — illegal (cur, target) status edge. Map to 409.
var ErrInvalidTransition = errors.New("consignmentnote: invalid status transition")

// ErrDispatchInProgress — the note is dispatching (a saga attempt is running): a person may not move it, and a
// request to dispatch it with another docket is refused until the attempt settles. Map to 409 dispatch_in_progress.
var ErrDispatchInProgress = errors.New("consignmentnote: a dispatch is in progress")

// ID is a UUIDv7.
type ID string

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// String returns the underlying UUID string.
func (id ID) String() string { return string(id) }

// OrderID is the cross-module reference to `orders.orders(id)`. Modelled
// as a local STRING-typed alias rather than importing the order package
// — the modular monolith doctrine forbids domain-domain imports; the
// wire-stable UUID is the inter-module contract.
type OrderID string

// IsZero reports whether o is unset.
func (o OrderID) IsZero() bool { return o == "" }

// String returns the underlying UUID string.
func (o OrderID) String() string { return string(o) }

// LeadID is the cross-module reference to the order's customer lead (a CRM lead), copied onto the note
// when it is created: a note follows its order's lead scope (ADR 0076 N-9), and the lead lets the note
// list of a restricted caller be bound in Dispatch's own table. The order's lead never changes.
type LeadID string

// String returns the underlying UUID string.
func (l LeadID) String() string { return string(l) }

// ConsignmentNote is the aggregate root. One row per shipment in
// `dispatch.consignment_notes`.
type ConsignmentNote struct {
	id                 ID
	tenantID           tenancy.ID
	orderID            OrderID
	customerLeadID     LeadID
	status             Status
	carrierName        string
	docketNumber       string
	boxCount           int32
	weightGrams        int64
	expectedDeliveryAt *time.Time
	dispatchedAt       *time.Time
	inTransitAt        *time.Time
	deliveredAt        *time.Time
	failedAt           *time.Time
	failureReason      string
	// correctionReason says why the note was last corrected by hand; the row history keeps the earlier ones.
	correctionReason string
	// the saga of the last dispatch attempt (design X4E §2): its id, when and by whom it was asked, and how
	// it ended when it failed. dispatchFailureCode and dispatchFailedAt are empty unless dispatch_failed.
	dispatchAttemptID   string
	dispatchRequestedAt *time.Time
	dispatchRequestedBy memberid.ID
	dispatchFailureCode FailureCode
	dispatchFailedAt    *time.Time
	// packedAt is the pack of the order this note serves (the moment Orders packed it): a reopen withdraws only a note
	// of an earlier pack, and only a newer pack refreshes the note (F7). withdrawnAt is the reopen that withdrew it, set
	// exactly while the note is withdrawn.
	packedAt    time.Time
	withdrawnAt *time.Time
	// pendingRepack is a newer pack of the order that reached Dispatch while an attempt was running (T8 re-review 2): it
	// is applied when the attempt fails and kept as a record when it succeeds. nil when none.
	pendingRepack         *Repack
	createdAt             time.Time
	version               int64 // bumped by the database on every write
	createdByMembershipID memberid.ID
	// The order's invoice as Orders issued it, copied in by the adapter (read only here), and the recorded e-way bill.
	invoiceNumber  string
	ewayValuePaise int64
	ewayBill       *EwayBill

	events []Event
}

// NewInput is the ctor input. The aggregate starts in `pending` —
// docket number + dispatch timestamp arrive later via mutators.
type NewInput struct {
	ID                    ID
	TenantID              tenancy.ID
	OrderID               OrderID
	CustomerLeadID        LeadID // the order's customer lead; required
	CarrierName           string
	BoxCount              int32
	WeightGrams           int64
	ExpectedDeliveryAt    *time.Time
	CreatedByMembershipID memberid.ID
	Now                   time.Time
	// RulesJudgedAt is the moment the pack rules are judged at (a delivery date
	// before it is in the past). Zero means Now. The packed-event path passes
	// the moment the order was packed, so a pack Orders accepted is never
	// refused because the event was consumed later.
	RulesJudgedAt time.Time
	// PackedAt is the pack of the order the note serves (the packed event's moment). Zero means Now (the HTTP create
	// route, which has no pack moment).
	PackedAt time.Time
}

// New constructs a pending ConsignmentNote.
func New(in NewInput) (*ConsignmentNote, error) {
	if err := validateUUID("id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("order_id", in.OrderID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("customer_lead_id", in.CustomerLeadID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("created_by_membership_id", in.CreatedByMembershipID.String()); err != nil {
		return nil, err
	}
	if in.Now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	// The pack rules live in common/parcel so Orders (which checks them before
	// it packs) and this aggregate cannot disagree.
	judgedAt := in.Now
	if !in.RulesJudgedAt.IsZero() {
		judgedAt = in.RulesJudgedAt
	}
	if err := parcel.Validate(parcel.Details{
		CarrierName: in.CarrierName, BoxCount: in.BoxCount,
		WeightGrams: in.WeightGrams, ExpectedDeliveryAt: in.ExpectedDeliveryAt,
	}, judgedAt); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	carrier := strings.TrimSpace(in.CarrierName)
	packedAt := in.PackedAt
	if packedAt.IsZero() {
		packedAt = in.Now
	}
	cn := &ConsignmentNote{
		id:                    in.ID,
		tenantID:              in.TenantID,
		orderID:               in.OrderID,
		customerLeadID:        in.CustomerLeadID,
		status:                StatusPending,
		carrierName:           carrier,
		boxCount:              in.BoxCount,
		weightGrams:           in.WeightGrams,
		expectedDeliveryAt:    in.ExpectedDeliveryAt,
		packedAt:              packedAt,
		createdAt:             in.Now,
		createdByMembershipID: in.CreatedByMembershipID,
	}
	cn.recordEvent(CreatedEvent{
		ConsignmentNoteID:     cn.id,
		TenantID:              cn.tenantID,
		OrderID:               cn.orderID,
		CarrierName:           cn.carrierName,
		BoxCount:              cn.boxCount,
		WeightGrams:           cn.weightGrams,
		ExpectedDeliveryAt:    cn.expectedDeliveryAt,
		CreatedAt:             cn.createdAt,
		CreatedByMembershipID: cn.createdByMembershipID,
	})
	return cn, nil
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

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                    ID
	TenantID              tenancy.ID
	OrderID               OrderID
	CustomerLeadID        LeadID
	Status                Status
	CarrierName           string
	DocketNumber          string
	BoxCount              int32
	WeightGrams           int64
	ExpectedDeliveryAt    *time.Time
	DispatchedAt          *time.Time
	InTransitAt           *time.Time
	DeliveredAt           *time.Time
	FailedAt              *time.Time
	FailureReason         string
	CorrectionReason      string
	DispatchAttemptID     string
	DispatchRequestedAt   *time.Time
	DispatchRequestedBy   memberid.ID
	DispatchFailureCode   FailureCode
	DispatchFailedAt      *time.Time
	PackedAt              time.Time
	WithdrawnAt           *time.Time
	PendingRepack         *Repack
	CreatedAt             time.Time
	Version               int64
	CreatedByMembershipID memberid.ID
	InvoiceNumber         string
	EwayValuePaise        int64
	EwayBill              *EwayBill
}

// UnmarshalFromDB rehydrates without re-validating.
func UnmarshalFromDB(s Snapshot) *ConsignmentNote {
	return &ConsignmentNote{
		id:                  s.ID,
		tenantID:            s.TenantID,
		orderID:             s.OrderID,
		customerLeadID:      s.CustomerLeadID,
		status:              s.Status,
		carrierName:         s.CarrierName,
		docketNumber:        s.DocketNumber,
		boxCount:            s.BoxCount,
		weightGrams:         s.WeightGrams,
		expectedDeliveryAt:  s.ExpectedDeliveryAt,
		dispatchedAt:        s.DispatchedAt,
		inTransitAt:         s.InTransitAt,
		deliveredAt:         s.DeliveredAt,
		failedAt:            s.FailedAt,
		failureReason:       s.FailureReason,
		correctionReason:    s.CorrectionReason,
		dispatchAttemptID:   s.DispatchAttemptID,
		dispatchRequestedAt: s.DispatchRequestedAt,
		dispatchRequestedBy: s.DispatchRequestedBy,
		dispatchFailureCode: s.DispatchFailureCode,
		dispatchFailedAt:    s.DispatchFailedAt,
		packedAt:            s.PackedAt,
		withdrawnAt:         s.WithdrawnAt,
		pendingRepack:       s.PendingRepack,
		createdAt:           s.CreatedAt, version: s.Version,
		createdByMembershipID: s.CreatedByMembershipID,
		invoiceNumber:         s.InvoiceNumber,
		ewayValuePaise:        s.EwayValuePaise,
		ewayBill:              s.EwayBill,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the aggregate identity.
func (cn *ConsignmentNote) ID() ID { return cn.id }

// TenantID returns the owning tenant.
func (cn *ConsignmentNote) TenantID() tenancy.ID { return cn.tenantID }

// OrderID returns the linked order.
func (cn *ConsignmentNote) OrderID() OrderID { return cn.orderID }

// CustomerLeadID returns the customer lead of the linked order (the note's lead scope).
func (cn *ConsignmentNote) CustomerLeadID() LeadID { return cn.customerLeadID }

// Status returns the current lifecycle status.
func (cn *ConsignmentNote) Status() Status { return cn.status }

// CarrierName returns the carrier identifier (e.g. "BlueDart").
func (cn *ConsignmentNote) CarrierName() string { return cn.carrierName }

// DocketNumber returns the carrier-assigned tracking number; empty
// when still pending.
func (cn *ConsignmentNote) DocketNumber() string { return cn.docketNumber }

// BoxCount returns the shipment box count.
func (cn *ConsignmentNote) BoxCount() int32 { return cn.boxCount }

// WeightGrams returns the shipment weight.
func (cn *ConsignmentNote) WeightGrams() int64 { return cn.weightGrams }

// ExpectedDeliveryAt returns the carrier's promised delivery date.
func (cn *ConsignmentNote) ExpectedDeliveryAt() *time.Time { return cn.expectedDeliveryAt }

// DispatchedAt returns when goods left the warehouse.
func (cn *ConsignmentNote) DispatchedAt() *time.Time { return cn.dispatchedAt }

// InTransitAt returns the first carrier in-transit scan timestamp.
func (cn *ConsignmentNote) InTransitAt() *time.Time { return cn.inTransitAt }

// DeliveredAt returns the delivery confirmation timestamp.
func (cn *ConsignmentNote) DeliveredAt() *time.Time { return cn.deliveredAt }

// FailedAt returns the failure timestamp.
func (cn *ConsignmentNote) FailedAt() *time.Time { return cn.failedAt }

// FailureReason returns the carrier-supplied failure reason.
func (cn *ConsignmentNote) FailureReason() string { return cn.failureReason }

// CorrectionReason returns why the note was last corrected; empty when it never was.
func (cn *ConsignmentNote) CorrectionReason() string { return cn.correctionReason }

// CreatedAt returns the row-creation timestamp.
func (cn *ConsignmentNote) CreatedAt() time.Time { return cn.createdAt }

// Version is the stored row's write count when it was read.
func (cn *ConsignmentNote) Version() int64 { return cn.version }

// PackedAt returns the pack of the order the note serves.
func (cn *ConsignmentNote) PackedAt() time.Time { return cn.packedAt }

// WithdrawnAt returns the reopen that withdrew the note; nil unless it is withdrawn.
func (cn *ConsignmentNote) WithdrawnAt() *time.Time { return cn.withdrawnAt }

// Withdraw takes the note out of the dispatch flow because its order went back to quotation at reopenedAt (apply credit
// plan 2 T8): a pending or dispatch_failed note made by a pack before the reopen becomes withdrawn. A note of a later
// pack (the order was packed again first) is kept, and so is a note past dispatch or already withdrawn. It reports
// whether the note moved. The reopen and the next pack reach Dispatch in either order, so this decides by the stored
// pack time, never by arrival. No event: the order already knows; a withdrawal is Dispatch's own.
func (cn *ConsignmentNote) Withdraw(reopenedAt time.Time) bool {
	if cn.status != StatusPending && cn.status != StatusDispatchFailed {
		return false
	}
	if reopenedAt.IsZero() || !cn.packedAt.Before(reopenedAt) {
		return false
	}
	cn.status = StatusWithdrawn
	cn.withdrawnAt = &reopenedAt
	cn.dispatchFailureCode, cn.dispatchFailedAt = "", nil
	return true
}

// Repack is a newer pack of the note's order: its carrier, boxes, weight, delivery date and moment, and who packed it.
// RulesJudgedAt is the moment the pack rules are judged at (zero: PackedAt).
type Repack struct {
	CarrierName        string
	BoxCount           int32
	WeightGrams        int64
	ExpectedDeliveryAt *time.Time
	PackedAt           time.Time
	RulesJudgedAt      time.Time
	By                 memberid.ID
}

// validate is the pack rules [New] checks, judged at RulesJudgedAt (zero: PackedAt).
func (p Repack) validate() error {
	judgedAt := p.RulesJudgedAt
	if judgedAt.IsZero() {
		judgedAt = p.PackedAt
	}
	if err := parcel.Validate(parcel.Details{
		CarrierName: p.CarrierName, BoxCount: p.BoxCount, WeightGrams: p.WeightGrams, ExpectedDeliveryAt: p.ExpectedDeliveryAt,
	}, judgedAt); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// Repack refreshes the note for a pack newer than the one it serves: a pending, withdrawn or dispatch_failed note becomes
// pending with the pack's details and moment. A newer pack of a dispatching note is recorded on the note instead (T8
// re-review 2: decided by a stored fact, never by retry timing), unless a pack not older is recorded already: the
// running attempt keeps the note it serves, and [ConsignmentNote.ApplyPendingRepack] applies the recorded pack if the
// attempt fails. An older or equal pack (a redelivery), or a note past dispatch (dispatched is history: the goods left
// under its attempt), changes nothing. It reports whether the note changed. The pack rules are the ones [New] checks.
func (cn *ConsignmentNote) Repack(p Repack) (bool, error) {
	if !p.PackedAt.After(cn.packedAt) {
		return false, nil
	}
	switch cn.status {
	case StatusPending, StatusWithdrawn, StatusDispatchFailed:
	case StatusDispatching:
		return cn.recordPendingRepack(p)
	default:
		return false, nil
	}
	if err := p.validate(); err != nil {
		return false, err
	}
	cn.refresh(p)
	return true, nil
}

// recordPendingRepack keeps p on the dispatching note unless a pack not older than p is recorded already.
func (cn *ConsignmentNote) recordPendingRepack(p Repack) (bool, error) {
	if cn.pendingRepack != nil && !p.PackedAt.After(cn.pendingRepack.PackedAt) {
		return false, nil
	}
	if err := p.validate(); err != nil {
		return false, err
	}
	p.CarrierName, p.RulesJudgedAt = strings.TrimSpace(p.CarrierName), time.Time{}
	cn.pendingRepack = &p
	return true, nil
}

// ApplyPendingRepack makes a note whose attempt failed serve the pack recorded while the attempt ran: a pending, withdrawn
// or dispatch_failed note with a recorded pack newer than its own becomes pending with that pack, and the record is
// cleared. A dispatching note (the attempt runs) or a note past dispatch (the record stays, readable) changes nothing.
// It reports whether the note changed.
func (cn *ConsignmentNote) ApplyPendingRepack() (bool, error) {
	if cn.pendingRepack == nil {
		return false, nil
	}
	switch cn.status {
	case StatusPending, StatusWithdrawn, StatusDispatchFailed:
	default:
		return false, nil
	}
	p := *cn.pendingRepack
	cn.pendingRepack = nil
	if !p.PackedAt.After(cn.packedAt) {
		return true, nil // a record the note's own pack has overtaken: cleared
	}
	if err := p.validate(); err != nil {
		return false, err
	}
	cn.refresh(p)
	return true, nil
}

// PendingRepack returns the pack recorded while an attempt ran (a copy); nil when none.
func (cn *ConsignmentNote) PendingRepack() *Repack {
	if cn.pendingRepack == nil {
		return nil
	}
	p := *cn.pendingRepack
	return &p
}

// refresh makes the note pending, serving p.
func (cn *ConsignmentNote) refresh(p Repack) {
	cn.status = StatusPending
	cn.carrierName = strings.TrimSpace(p.CarrierName)
	cn.boxCount, cn.weightGrams, cn.expectedDeliveryAt = p.BoxCount, p.WeightGrams, p.ExpectedDeliveryAt
	cn.packedAt = p.PackedAt
	cn.withdrawnAt = nil
	cn.dispatchFailureCode, cn.dispatchFailedAt = "", nil
}

// CreatedByMembershipID returns the actor.
func (cn *ConsignmentNote) CreatedByMembershipID() memberid.ID { return cn.createdByMembershipID }

// ----- State transitions ----------------------------------------------------

// DispatchAttemptID returns the id of the last dispatch attempt (a UUIDv7 minted when the dispatch was
// accepted); empty until one was requested.
func (cn *ConsignmentNote) DispatchAttemptID() string { return cn.dispatchAttemptID }

// DispatchRequestedAt returns when the last attempt was asked (or sent again while stalled).
func (cn *ConsignmentNote) DispatchRequestedAt() *time.Time { return cn.dispatchRequestedAt }

// DispatchRequestedBy returns who asked for the last attempt: the actor of its outcome.
func (cn *ConsignmentNote) DispatchRequestedBy() memberid.ID { return cn.dispatchRequestedBy }

// DispatchFailureCode returns why the last attempt failed; empty unless the note is dispatch_failed.
func (cn *ConsignmentNote) DispatchFailureCode() FailureCode { return cn.dispatchFailureCode }

// DispatchFailedAt returns when the last attempt failed; nil unless the note is dispatch_failed.
func (cn *ConsignmentNote) DispatchFailedAt() *time.Time { return cn.dispatchFailedAt }

// StallRule decides whether a saga record that is still pending has waited too long for its answer. The one
// rule of every saga record is messaging.SagaStalled; the composition root hands it in, because the domain
// imports no messaging (design X4E §6, ADR 0086).
type StallRule func(pending bool, requestedAt, now time.Time) bool

// Stalled reports a dispatching note whose request the stall rule finds unanswered for too long. It is
// derived on read and never stored; there is no timer that fails the note (a timer racing a late success is
// the one way to leave work half-done, design X4E §6).
func (cn *ConsignmentNote) Stalled(now time.Time, stalled StallRule) bool {
	return IsStalled(cn.status, cn.dispatchRequestedAt, now, stalled)
}

// IsStalled is [ConsignmentNote.Stalled] on the facts it reads, for the read side that holds a row's status
// and request time without the aggregate: only a dispatching note with a request time can be stalled.
func IsStalled(status Status, requestedAt *time.Time, now time.Time, stalled StallRule) bool {
	return requestedAt != nil && stalled(status == StatusDispatching, *requestedAt, now)
}

// ----- State transitions ----------------------------------------------------

// ValidateDocketNumber is the docket number rule of [ConsignmentNote.RequestDispatch] on its
// own: required, within the database limit. The dispatch asks it before it reads anything or
// sends a request, so a bad docket is refused before the saga starts.
func ValidateDocketNumber(docketNumber string) error {
	doc := strings.TrimSpace(docketNumber)
	if doc == "" {
		return fmt.Errorf("%w: docket_number required", ErrInvalid)
	}
	if err := textlimit.Chars("docket_number", doc, MaxDocketNumberChars); err != nil { // DB CHECK length() <= 100
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// RequestDispatch starts one dispatch attempt: pending or dispatch_failed → dispatching with the
// docket, recording [DispatchRequestedEvent] (Orders answers it). attemptID is a UUID minted by the
// caller; actor asked.
//
// A note already dispatching with the same docket starts nothing (a second press while the
// saga runs; the same attempt is sent again only by [ConsignmentNote.ResendDispatch]); with another docket
// it is [ErrDispatchInProgress]. A note already dispatched with the same docket is a no-op, with another
// docket [ErrInvalid] (operator typo or wrong carrier). Any later status refuses the edge.
func (cn *ConsignmentNote) RequestDispatch(attemptID, docketNumber string, actor memberid.ID, now time.Time) error {
	if err := ValidateDocketNumber(docketNumber); err != nil {
		return err
	}
	doc := strings.TrimSpace(docketNumber)
	switch cn.status {
	case StatusDispatching:
		if cn.docketNumber != doc {
			return fmt.Errorf("%w: docket_number %q requested while %q is being dispatched", ErrDispatchInProgress, doc, cn.docketNumber)
		}
		return nil
	case StatusDispatched:
		if cn.docketNumber != doc {
			return fmt.Errorf("%w: docket_number mismatch on re-mark (existing %q, supplied %q)", ErrInvalid, cn.docketNumber, doc)
		}
		return nil
	case StatusPending, StatusDispatchFailed:
	default:
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, cn.status, StatusDispatching)
	}
	if err := validateUUID("attempt_id", attemptID); err != nil {
		return err
	}
	if err := validateUUID("actor", actor.String()); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	cn.status = StatusDispatching
	cn.docketNumber = doc
	cn.dispatchAttemptID = attemptID
	cn.dispatchRequestedBy = actor
	cn.dispatchRequestedAt = &now
	cn.dispatchFailureCode, cn.dispatchFailedAt = "", nil
	cn.recordDispatchRequested()
	return nil
}

// ResendDispatch sends the request of a stalled attempt again, with the same attempt id: the participants
// answer from their ledgers, so a lost hop heals and nothing acts twice. It reports whether it did. The
// stall clock restarts, so a note is sent again at most once per bound.
func (cn *ConsignmentNote) ResendDispatch(now time.Time, stalled StallRule) bool {
	if !cn.Stalled(now, stalled) {
		return false
	}
	cn.dispatchRequestedAt = &now
	cn.recordDispatchRequested()
	return true
}

func (cn *ConsignmentNote) recordDispatchRequested() {
	cn.recordEvent(DispatchRequestedEvent{
		ConsignmentNoteID: cn.id,
		TenantID:          cn.tenantID,
		OrderID:           cn.orderID,
		AttemptID:         cn.dispatchAttemptID,
		DocketNumber:      cn.docketNumber,
		RequestedBy:       cn.dispatchRequestedBy,
		RequestedAt:       *cn.dispatchRequestedAt,
	})
}

// CompleteDispatch settles the attempt as a success: dispatching → dispatched, stamping dispatchedAt and
// recording the status change (the Dispatched integration event). An answer for another attempt, or for a
// note no longer dispatching, changes nothing (a redelivery, or a late answer of an older attempt). It reports
// whether the note moved.
func (cn *ConsignmentNote) CompleteDispatch(attemptID string, now time.Time) bool {
	if cn.status != StatusDispatching || cn.dispatchAttemptID != attemptID || now.IsZero() {
		return false
	}
	cn.status = StatusDispatched
	cn.dispatchedAt = &now
	cn.recordEvent(StatusChangedEvent{
		ConsignmentNoteID:        cn.id,
		TenantID:                 cn.tenantID,
		OrderID:                  cn.orderID,
		PriorStatus:              StatusDispatching,
		NewStatus:                StatusDispatched,
		TransitionedAt:           now,
		TransitionedByMembership: cn.dispatchRequestedBy,
	})
	return true
}

// FailDispatch settles the attempt as a failure: dispatching → dispatch_failed with the refusing module's
// code, from the closed list [FailureCode] (else [ErrInvalid]). Another attempt or another state changes
// nothing. It reports whether the note moved.
func (cn *ConsignmentNote) FailDispatch(attemptID string, code FailureCode, now time.Time) (bool, error) {
	if !code.IsValid() {
		return false, fmt.Errorf("%w: failure code %q not in catalogue", ErrInvalid, code)
	}
	if cn.status != StatusDispatching || cn.dispatchAttemptID != attemptID || now.IsZero() {
		return false, nil
	}
	cn.status = StatusDispatchFailed
	cn.dispatchFailureCode = code
	cn.dispatchFailedAt = &now
	cn.recordEvent(DispatchFailedEvent{
		ConsignmentNoteID: cn.id,
		TenantID:          cn.tenantID,
		OrderID:           cn.orderID,
		AttemptID:         attemptID,
		Code:              code,
		RequestedBy:       cn.dispatchRequestedBy,
		FailedAt:          now,
	})
	return true, nil
}

// MarkInTransit flips dispatched → in_transit. Typically driven by
// the carrier-webhook subscriber. A dispatching note is [ErrDispatchInProgress].
func (cn *ConsignmentNote) MarkInTransit(actor memberid.ID, now time.Time) error {
	if cn.status == StatusDispatching {
		return ErrDispatchInProgress
	}
	if err := cn.advance(StatusInTransit, actor, now); err != nil {
		return err
	}
	if cn.inTransitAt == nil {
		cn.inTransitAt = &now
	}
	return nil
}

// MarkDelivered transitions to the terminal-success state. Publishes
// DeliveredEvent → Orders subscriber transitions Order to delivered.
// Acceptable from dispatched OR in_transit (some carriers skip the
// in-transit scan + jump straight from dispatched → delivered). A dispatching
// note is [ErrDispatchInProgress].
func (cn *ConsignmentNote) MarkDelivered(actor memberid.ID, now time.Time) error {
	if cn.status == StatusDispatching {
		return ErrDispatchInProgress
	}
	if err := cn.advance(StatusDelivered, actor, now); err != nil {
		return err
	}
	if cn.deliveredAt == nil {
		cn.deliveredAt = &now
	}
	return nil
}

// MarkFailed records a failed delivery with the carrier's reason: only goods that left can fail (dispatched or
// in_transit; a repeat on a failed note is a no-op). A dispatching note is [ErrDispatchInProgress]: only the saga, or a
// cancelled order ([ConsignmentNote.CancelForOrder]), ends it.
func (cn *ConsignmentNote) MarkFailed(reason string, actor memberid.ID, now time.Time) error {
	switch cn.status {
	case StatusDispatching:
		return ErrDispatchInProgress
	case StatusDispatched, StatusInTransit, StatusFailed:
		return cn.fail(reason, actor, now)
	}
	return fmt.Errorf("%w: only dispatched goods can fail delivery (note is %s)", ErrInvalidTransition, cn.status)
}

// Redispatch sends a failed delivery out again on the same note (same order and invoice) under a new docket. The
// stock and the invoice already left with the first dispatch, so only the note moves: failed → dispatched. A note that
// never left is refused; a repeat with the same docket is a no-op.
func (cn *ConsignmentNote) Redispatch(docketNumber string, actor memberid.ID, now time.Time) error {
	if err := ValidateDocketNumber(docketNumber); err != nil {
		return err
	}
	doc := strings.TrimSpace(docketNumber)
	if cn.status == StatusDispatched && cn.docketNumber == doc {
		return nil
	}
	if cn.status != StatusFailed || cn.dispatchedAt == nil {
		return fmt.Errorf("%w: only a failed delivery can be dispatched again (note is %s)", ErrInvalidTransition, cn.status)
	}
	if err := validateUUID("actor", actor.String()); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	cn.status = StatusDispatched
	cn.docketNumber, cn.dispatchedAt = doc, &now
	cn.inTransitAt, cn.failedAt, cn.failureReason = nil, nil, ""
	cn.recordEvent(StatusChangedEvent{
		ConsignmentNoteID:        cn.id,
		TenantID:                 cn.tenantID,
		OrderID:                  cn.orderID,
		PriorStatus:              StatusFailed,
		NewStatus:                StatusDispatched,
		TransitionedAt:           now,
		TransitionedByMembership: actor,
	})
	return nil
}

// CancelForOrder fails the note because its order was cancelled (a compensation, not a person's
// edge): from any non-terminal status, a dispatching note included. A cancelled order is either refused
// by Orders (the cancel committed first, so the attempt fails anyway) or was already dispatched, so
// failing the note is consistent either way; the attempt's late success then no longer applies.
func (cn *ConsignmentNote) CancelForOrder(reason string, actor memberid.ID, now time.Time) error {
	return cn.fail("order cancelled: "+reason, actor, now)
}

func (cn *ConsignmentNote) fail(reason string, actor memberid.ID, now time.Time) error {
	r := strings.TrimSpace(reason)
	if r == "" {
		return fmt.Errorf("%w: failure reason required", ErrInvalid)
	}
	if err := textlimit.Chars("reason", r, MaxFailureReasonChars); err != nil { // DB CHECK length() <= 1000
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := cn.advance(StatusFailed, actor, now); err != nil {
		return err
	}
	cn.failureReason = r
	if cn.failedAt == nil {
		cn.failedAt = &now
	}
	return nil
}

// advance is the shared transition primitive: idempotent on self,
// terminal-guard, canAdvance check, event emission.
func (cn *ConsignmentNote) advance(target Status, actor memberid.ID, now time.Time) error {
	if cn.status == target {
		return nil
	}
	if cn.status.IsTerminal() {
		return fmt.Errorf("%w: cannot transition from terminal status %s", ErrInvalidTransition, cn.status)
	}
	if !canAdvance(cn.status, target) {
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, cn.status, target)
	}
	if actor == "" {
		return fmt.Errorf("%w: actor required", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	prior := cn.status
	cn.status = target
	cn.recordEvent(StatusChangedEvent{
		ConsignmentNoteID:        cn.id,
		TenantID:                 cn.tenantID,
		OrderID:                  cn.orderID,
		PriorStatus:              prior,
		NewStatus:                target,
		TransitionedAt:           now,
		TransitionedByMembership: actor,
	})
	return nil
}

// ----- Events --------------------------------------------------------------

// PullEvents drains the recorded domain events.
func (cn *ConsignmentNote) PullEvents() []Event {
	if len(cn.events) == 0 {
		return nil
	}
	out := cn.events
	cn.events = nil
	return out
}

func (cn *ConsignmentNote) recordEvent(e Event) { cn.events = append(cn.events, e) }
