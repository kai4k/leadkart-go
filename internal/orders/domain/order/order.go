// Package order owns the [Order] aggregate — the state machine that walks an
// approved [quotation.Quotation] from confirmation through delivery (BRD §6.4,
// ADR 0063).
//
// Order is the load-bearing state machine of the fulfillment saga: subscribers
// to its integration events drive inventory reservations, dispatch-note
// creation, and notification fan-out. Its state column IS the saga state
// (ADR 0063 §4).
//
// Items snapshot: on QuotationApproved the Order freezes a copy of the approved
// revision's items (confirmed_items) and carries it through the lifecycle, so
// post-approval Quotation revisions (a fresh draft for the NEXT order) don't
// affect the in-flight Order.
//
// Money: every monetary field is int64 paise. Totals are derived from the items
// snapshot at ctor/transition time and stored on the row for read-side
// convenience. Per ADR 0061 (Stripe canon): never float, never decimal.
package order

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ErrStockExpired is returned when an order is packed or invoiced while it holds stock that may not be sold: inside
// the company's no-sale window or past its printed expiry.
var ErrStockExpired = errors.New("order: held stock may no longer be sold")

// ErrInvalid is the sentinel for ctor / input invariant violations. Map to HTTP 422.
var ErrInvalid = errors.New("order: invalid")

// MaxCancellationReasonChars mirrors the CHECK on orders.orders.cancellation_reason.
const MaxCancellationReasonChars = 1000

// ErrTokenAlreadyRecorded is returned by [Order.RecordToken] for a token_paid order whose token is other money: the
// order is already past quotation_approved because its token was taken.
var ErrTokenAlreadyRecorded = errors.New("order: token payment already recorded")

// ErrCancelled is returned by [Order.RecordToken] for a cancelled order: it takes no token.
var ErrCancelled = errors.New("order: the order is cancelled")

// ErrNotAwaitingToken is returned by [Order.RecordToken] for an order past its token (confirmed or later) that never
// took this one: its token was settled another way.
var ErrNotAwaitingToken = errors.New("order: the order is not waiting for its token")

// ErrInvalidTransition is returned for a mutator against a terminal state or an
// illegal (cur, target) edge. Map to HTTP 409.
var ErrInvalidTransition = errors.New("order: invalid state transition")

// ErrDispatchInProgress is returned by [Order.Cancel] while a dispatch attempt holds the order
// (dispatching): the goods are being shipped. Map to HTTP 409 order_dispatch_in_progress.
var ErrDispatchInProgress = errors.New("order: a dispatch is in progress")

// ErrStockReleasePending is returned by [Order.Confirm] while the stock of the order's last return to quotation is not
// released yet: Inventory has not answered the release ([Order.StockReleased]). Map to HTTP 409
// order_stock_release_pending.
var ErrStockReleasePending = errors.New("order: the stock of the order is still being released")

// ErrTokenWithdrawn is a confirm of a token_paid order whose token money is gone: the money side took it away (a token
// receipt cancelled, a cheque line returned after clearance) and the order's own step that follows has not run yet. Map
// to HTTP 409 order_token_withdrawn.
var ErrTokenWithdrawn = errors.New("order: the money that paid the token is gone")

// ErrNotPacked is returned when an order that is not packed (and has no invoice) is invoiced: it was sent back to
// quotation, or cancelled, after the pack that asked for the invoice. Map to HTTP 409 order_not_packed; the auto-invoice
// acknowledges it.
var ErrNotPacked = errors.New("order: the order is not packed")

// ID is a UUIDv7.
type ID string

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// String returns the underlying UUID string.
func (id ID) String() string { return string(id) }

// Order is the aggregate root: one per-tenant row in orders.orders; the
// confirmed items snapshot lives in orders.order_items keyed by
// (tenant_id, order_id, line_number).
type Order struct {
	id                  ID
	tenantID            tenancy.ID
	approvedQuotationID quotation.ID
	customerLeadID      quotation.CustomerLeadID
	state               State
	confirmedItems      []quotation.LineItem // frozen snapshot from quotation tip on approval
	// taxBasis is the quotation revision's place of supply, company state and round-off rule, frozen
	// with the items; totals are worked out on it once, at creation (quotation.ComputeTotals).
	taxBasis quotation.TaxBasis
	totals   quotation.Totals

	// Optional linkage IDs populated by downstream mutators.
	invoiceID         string // set when state >= invoiced
	consignmentNoteID string // set when state >= dispatched

	// Major-transition timestamps, surfaced on the row for read-side
	// dashboards without hitting the outbox.
	confirmedAt  *time.Time
	packedAt     *time.Time
	invoicedAt   *time.Time
	dispatchedAt *time.Time
	deliveredAt  *time.Time
	completedAt  *time.Time
	// deliveryCorrectedAt is when Dispatch last took a delivery back; a delivery no later than it is stale.
	deliveryCorrectedAt *time.Time
	cancelledAt         *time.Time
	cancellationReason  string
	// cancelMoney is what the cancel did with the money on the order: the person's choice, "" when none was on it.
	cancelMoney MoneyChoice
	// cancelRequest is the cancel's whole request to the settlement (see [CancelRequest]); zero until cancelled.
	cancelRequest CancelRequest

	createdAt             time.Time
	version               int64 // bumped by the database on every write
	createdByMembershipID memberid.ID
	// sellerMembershipID gets the sales credit for the order (sales targets): the customer
	// lead's assignee when the order was created. Stored, never recomputed.
	sellerMembershipID memberid.ID

	cut orderCut

	// numberSeq is the order's place in the company's sales-order sequence (LB-8): SO-1042 is seq 1042.
	numberSeq int64

	// creditTermsDays is the credit terms the order was confirmed under (nil until confirm); the
	// invoice copies them. creditOverride* record a confirm past a credit hold.
	creditTermsDays      *int
	creditOverrideBy     memberid.ID
	creditOverrideReason string
	creditOverrideAt     *time.Time

	// tokenRef is the money that paid the token (zero: no token yet, or one taken by hand).
	tokenRef TokenRef

	// advanceRequiredPaise is the advance due at confirm (nil until confirm); advanceWaived is a confirm past a short
	// advance, under the credit override.
	advanceRequiredPaise *int64
	advanceWaived        bool
	// stock is what Inventory answered about the reservation asked at confirm (stock.go).
	stock orderStock

	// reservationRequestID is the request the confirm asked Inventory to reserve the order's stock under ("" before a
	// confirm, and after a return to quotation). stockReleaseRequestID is the release a return to quotation asked for,
	// with when it asked; set until Inventory answers it ([Order.StockReleased]), and a confirm waits for it.
	reservationRequestID    string
	stockReleaseRequestID   string
	stockReleaseRequestedAt *time.Time
	// stockReleaseAsk is what the first ask of the release said (set with it, cleared with it): a Try again sends it as it was.
	stockReleaseAsk StockReleaseAsk

	events []Event
}

// MaxCreditOverrideReason bounds the override reason (the column's CHECK).
const MaxCreditOverrideReason = 300

// CreditTermsDays is the credit terms snapshotted at confirm, nil before.
func (o *Order) CreditTermsDays() *int { return o.creditTermsDays }

// CreditOverride is who confirmed the order past a credit hold, why and when; the reason is empty
// when there was no override.
func (o *Order) CreditOverride() (by memberid.ID, reason string, at *time.Time) {
	return o.creditOverrideBy, o.creditOverrideReason, o.creditOverrideAt
}

// SnapshotCreditTerms records the credit terms the order is confirmed under. Once only: a confirm
// is the moment the terms are resolved, and a later change of the customer's terms never moves them.
func (o *Order) SnapshotCreditTerms(days int) error {
	if days < 0 || days > 365 {
		return fmt.Errorf("%w: credit terms are 0 to 365 days", ErrInvalid)
	}
	if o.creditTermsDays == nil {
		o.creditTermsDays = &days
	}
	return nil
}

// RecordCreditOverride records that actor confirmed the order past a credit hold, with a reason.
func (o *Order) RecordCreditOverride(actor memberid.ID, reason string, now time.Time) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > MaxCreditOverrideReason {
		return fmt.Errorf("%w: a credit override needs a reason of 1 to %d characters", ErrInvalid, MaxCreditOverrideReason)
	}
	o.creditOverrideBy, o.creditOverrideReason, o.creditOverrideAt = actor, reason, &now
	return nil
}

// NewInput is the [New] constructor input, supplied by the
// ApproveQuotationCommand handler. ConfirmedItems is the caller's frozen
// revision items; totals are computed inside the ctor for invariant integrity.
type NewInput struct {
	ID                    ID
	TenantID              tenancy.ID
	ApprovedQuotationID   quotation.ID
	CustomerLeadID        quotation.CustomerLeadID
	ConfirmedItems        []quotation.LineItem
	CreatedByMembershipID memberid.ID
	// SellerMembershipID is who gets the sales credit; empty means the creator.
	SellerMembershipID memberid.ID
	Now                time.Time
	// NumberSeq is the allocated sales-order number (documentnumber.Allocator), positive.
	NumberSeq int64
	// TaxBasis is the approved revision's basis (quotation.Revision.TaxBasis), copied and frozen.
	TaxBasis quotation.TaxBasis
	// TaxRule is the GST rule the totals are worked out by (gsttax.Sales, injected by the app layer).
	TaxRule quotation.TaxRule
}

// New constructs an Order in state quotation_approved. Sole entry point — an
// Order cannot start in any other state; it exists iff a Quotation was approved.
func New(in NewInput) (*Order, error) {
	if in.ID.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if in.TenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id required", ErrInvalid)
	}
	if in.ApprovedQuotationID.IsZero() {
		return nil, fmt.Errorf("%w: approved_quotation_id required", ErrInvalid)
	}
	if in.CustomerLeadID.IsZero() {
		return nil, fmt.Errorf("%w: customer_lead_id required", ErrInvalid)
	}
	if len(in.ConfirmedItems) == 0 {
		return nil, fmt.Errorf("%w: confirmed_items must be non-empty", ErrInvalid)
	}
	if in.CreatedByMembershipID == "" {
		return nil, fmt.Errorf("%w: created_by_membership_id required", ErrInvalid)
	}
	if in.Now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	if in.NumberSeq <= 0 {
		return nil, fmt.Errorf("%w: number_seq required (allocate via documentnumber.Allocator)", ErrInvalid)
	}
	for i := range in.ConfirmedItems {
		if err := in.ConfirmedItems[i].Validate(); err != nil {
			return nil, fmt.Errorf("%w: item[%d]: %w", ErrInvalid, i, err)
		}
	}

	itemsCopy := make([]quotation.LineItem, len(in.ConfirmedItems))
	copy(itemsCopy, in.ConfirmedItems)
	if err := in.TaxBasis.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	totals, err := quotation.ComputeTotals(itemsCopy, in.TaxBasis, in.TaxRule)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	seller := in.SellerMembershipID
	if seller == "" {
		seller = in.CreatedByMembershipID
	}

	o := &Order{
		id:                    in.ID,
		tenantID:              in.TenantID,
		approvedQuotationID:   in.ApprovedQuotationID,
		customerLeadID:        in.CustomerLeadID,
		state:                 StateQuotationApproved,
		stock:                 orderStock{state: StockNone},
		confirmedItems:        itemsCopy,
		taxBasis:              in.TaxBasis,
		totals:                totals,
		createdAt:             in.Now,
		createdByMembershipID: in.CreatedByMembershipID,
		sellerMembershipID:    seller,
		numberSeq:             in.NumberSeq,
	}
	o.recordEvent(CreatedEvent{
		OrderID:               o.id,
		TenantID:              o.tenantID,
		ApprovedQuotationID:   o.approvedQuotationID,
		CustomerLeadID:        o.customerLeadID,
		GrandTotalPaise:       o.totals.GrandTotalPaise,
		CreatedAt:             o.createdAt,
		CreatedByMembershipID: o.createdByMembershipID,
	})
	return o, nil
}

// Snapshot is the persistence DTO for [UnmarshalFromDB].
type Snapshot struct {
	ID                  ID
	TenantID            tenancy.ID
	ApprovedQuotationID quotation.ID
	CustomerLeadID      quotation.CustomerLeadID
	State               State
	ConfirmedItems      []quotation.LineItem
	TaxBasis            quotation.TaxBasis
	Totals              quotation.Totals
	InvoiceID           string
	ConsignmentNoteID   string
	ConfirmedAt         *time.Time
	PackedAt            *time.Time
	InvoicedAt          *time.Time
	DispatchedAt        *time.Time
	DeliveredAt         *time.Time
	CompletedAt         *time.Time
	DeliveryCorrectedAt *time.Time
	CancelledAt         *time.Time
	CancellationReason  string
	// CancelMoney is the cancel's money choice, "" when none (not cancelled, or no money on the order).
	CancelMoney MoneyChoice
	// CancelRequest is the cancel's request, zero when not cancelled.
	CancelRequest         CancelRequest
	CreatedAt             time.Time
	Version               int64
	CreatedByMembershipID memberid.ID
	SellerMembershipID    memberid.ID
	NumberSeq             int64
	CreditTermsDays       *int
	CreditOverrideBy      memberid.ID
	CreditOverrideReason  string
	CreditOverrideAt      *time.Time
	// TokenRef is the money that paid the token, zero when there is none.
	TokenRef TokenRef
	// AdvanceRequiredPaise and AdvanceWaived are the advance judged at confirm (nil / false before).
	AdvanceRequiredPaise *int64
	AdvanceWaived        bool
	// StockState and the rest are Inventory's answer about the reservation ('' reads as none).
	StockState       StockState
	StockRequestedAt *time.Time
	StockRequestedBy memberid.ID
	StockShortfalls  []Shortfall
	StockGap         *StockGap
	// ReservationRequestID, StockReleaseRequestID and StockReleaseRequestedAt are the stock requests of the order ("" / nil
	// for none).
	ReservationRequestID    string
	StockReleaseRequestID   string
	StockReleaseRequestedAt *time.Time
	// StockReleaseAsk is what the first ask of the release said, zero when none waits.
	StockReleaseAsk StockReleaseAsk
	// BackorderOf, ReducedBy, ReductionReason and ReducedAt are what cutting a short order left ("" / nil for none).
	BackorderOf     ID
	ReducedBy       memberid.ID
	ReductionReason string
	ReducedAt       *time.Time
}

// UnmarshalFromDB rehydrates the aggregate without re-validating. Adapter only.
func UnmarshalFromDB(s Snapshot) *Order {
	items := make([]quotation.LineItem, len(s.ConfirmedItems))
	copy(items, s.ConfirmedItems)
	return &Order{
		id:                  s.ID,
		tenantID:            s.TenantID,
		approvedQuotationID: s.ApprovedQuotationID,
		customerLeadID:      s.CustomerLeadID,
		state:               s.State,
		confirmedItems:      items,
		taxBasis:            s.TaxBasis,
		totals:              s.Totals,
		invoiceID:           s.InvoiceID,
		consignmentNoteID:   s.ConsignmentNoteID,
		confirmedAt:         s.ConfirmedAt,
		packedAt:            s.PackedAt,
		invoicedAt:          s.InvoicedAt,
		dispatchedAt:        s.DispatchedAt,
		deliveredAt:         s.DeliveredAt,
		completedAt:         s.CompletedAt,
		deliveryCorrectedAt: s.DeliveryCorrectedAt,
		cancelledAt:         s.CancelledAt,
		cancellationReason:  s.CancellationReason,
		cancelMoney:         s.CancelMoney,
		cancelRequest:       s.CancelRequest,
		createdAt:           s.CreatedAt, version: s.Version,
		createdByMembershipID: s.CreatedByMembershipID,
		sellerMembershipID:    s.SellerMembershipID,
		numberSeq:             s.NumberSeq,
		creditTermsDays:       s.CreditTermsDays,
		creditOverrideBy:      s.CreditOverrideBy,
		creditOverrideReason:  s.CreditOverrideReason,
		creditOverrideAt:      s.CreditOverrideAt,
		tokenRef:              s.TokenRef,
		advanceRequiredPaise:  s.AdvanceRequiredPaise,
		advanceWaived:         s.AdvanceWaived,
		stock:                 stockFromSnapshot(s),

		reservationRequestID:    s.ReservationRequestID,
		stockReleaseRequestID:   s.StockReleaseRequestID,
		stockReleaseRequestedAt: s.StockReleaseRequestedAt,
		stockReleaseAsk:         s.StockReleaseAsk,
		cut:                     orderCut{backorderOf: s.BackorderOf, reducedBy: s.ReducedBy, reductionReason: s.ReductionReason, reducedAt: s.ReducedAt},
	}
}

// ----- Getters --------------------------------------------------------------

// NumberSeq is the order's place in the company's sales-order sequence (SO-1042 is 1042).
func (o *Order) NumberSeq() int64 { return o.numberSeq }

// ID returns the aggregate identity.
func (o *Order) ID() ID { return o.id }

// TenantID returns the owning tenant.
func (o *Order) TenantID() tenancy.ID { return o.tenantID }

// ApprovedQuotationID returns the source quotation.
func (o *Order) ApprovedQuotationID() quotation.ID { return o.approvedQuotationID }

// CustomerLeadID returns the source CRM lead.
func (o *Order) CustomerLeadID() quotation.CustomerLeadID { return o.customerLeadID }

// State returns the current lifecycle state.
func (o *Order) State() State { return o.state }

// ProductQuantity is the quantity of one product the order confirmed (its lines of the product summed).
type ProductQuantity struct {
	ProductID string
	Quantity  int64
}

// ConfirmedPerProduct sums the confirmed lines per product, in first-seen order: what a dispatch hands to
// Inventory, which ships a hold only when it equals it.
func (o *Order) ConfirmedPerProduct() []ProductQuantity {
	var out []ProductQuantity
	at := map[string]int{}
	for _, it := range o.confirmedItems {
		i, seen := at[it.ProductID]
		if !seen {
			i = len(out)
			at[it.ProductID] = i
			out = append(out, ProductQuantity{ProductID: it.ProductID})
		}
		out[i].Quantity += it.Units()
	}
	return out
}

// ConfirmedItems returns a defensive copy of the frozen items snapshot.
func (o *Order) ConfirmedItems() []quotation.LineItem {
	out := make([]quotation.LineItem, len(o.confirmedItems))
	copy(out, o.confirmedItems)
	return out
}

// SubtotalPaise returns the sum-of-line-subtotals.
func (o *Order) SubtotalPaise() int64 { return o.totals.SubtotalPaise }

// TaxPaise returns the GST, all heads.
func (o *Order) TaxPaise() int64 { return o.totals.TaxPaise() }

// GrandTotalPaise returns subtotal + tax + round-off.
func (o *Order) GrandTotalPaise() int64 { return o.totals.GrandTotalPaise }

// Totals returns the order's money by head, worked out at creation.
func (o *Order) Totals() quotation.Totals { return o.totals }

// TaxBasis returns the place of supply, company state and round-off rule the order is taxed on.
func (o *Order) TaxBasis() quotation.TaxBasis { return o.taxBasis }

// InvoiceID returns the linked invoice ID once state >= invoiced;
// empty string otherwise.
func (o *Order) InvoiceID() string { return o.invoiceID }

// ConsignmentNoteID returns the linked dispatch ID once state >=
// dispatched; empty string otherwise.
func (o *Order) ConsignmentNoteID() string { return o.consignmentNoteID }

// CreatedAt returns the row-creation timestamp.
func (o *Order) CreatedAt() time.Time { return o.createdAt }

// Version is the stored row's write count when it was read.
func (o *Order) Version() int64 { return o.version }

// CreatedByMembershipID returns the actor who created the order.
func (o *Order) CreatedByMembershipID() memberid.ID { return o.createdByMembershipID }

// SellerMembershipID returns who gets the sales credit for the order.
func (o *Order) SellerMembershipID() memberid.ID { return o.sellerMembershipID }

// ConfirmedAt returns the confirmation timestamp.
func (o *Order) ConfirmedAt() *time.Time { return o.confirmedAt }

// PackedAt returns the packing timestamp.
func (o *Order) PackedAt() *time.Time { return o.packedAt }

// InvoicedAt returns the invoicing timestamp.
func (o *Order) InvoicedAt() *time.Time { return o.invoicedAt }

// DispatchedAt returns the dispatch timestamp.
func (o *Order) DispatchedAt() *time.Time { return o.dispatchedAt }

// DeliveredAt returns the delivery timestamp.
func (o *Order) DeliveredAt() *time.Time { return o.deliveredAt }

// DeliveryCorrectedAt returns when a delivery was last taken back; nil when none was.
func (o *Order) DeliveryCorrectedAt() *time.Time { return o.deliveryCorrectedAt }

// CompletedAt returns the completion timestamp.
func (o *Order) CompletedAt() *time.Time { return o.completedAt }

// CancelledAt returns the cancellation timestamp.
func (o *Order) CancelledAt() *time.Time { return o.cancelledAt }

// CancellationReason returns the cancellation reason.
func (o *Order) CancellationReason() string { return o.cancellationReason }

// ----- State transitions ----------------------------------------------------

// Confirm transitions token_paid → confirmed, or quotation_approved → confirmed when no advance is due (a credit
// sale), stamping confirmedAt, the advance judged and reservationRequestID: the request Inventory reserves the
// order's stock under (the confirming command mints it). Idempotent on self: a confirmed order
// keeps its first request. While the stock of a return to quotation is still being released it is
// [ErrStockReleasePending]: the reserve of this confirm must never meet the hold that release drains.
func (o *Order) Confirm(in ConfirmInput) error {
	if confirmed, err := o.confirmed(in.ReservationRequestID); confirmed || err != nil {
		return err
	}
	waived, err := judgeAdvance(o.state, o.creditOverrideReason, in)
	if err != nil {
		return err
	}
	return o.enterConfirmed(in, waived)
}

// enterConfirmed takes the confirm judged. What it stamps is entered once per confirm: a return to quotation clears it all.
func (o *Order) enterConfirmed(in ConfirmInput, waived bool) error {
	if err := o.advance(StateConfirmed, in.Actor, in.Now); err != nil {
		return err
	}
	o.reservationRequestID, o.confirmedAt = in.ReservationRequestID, &in.Now
	o.advanceRequiredPaise, o.advanceWaived = &in.AdvanceRequiredPaise, waived
	o.askStock(in.Actor, in.Now)
	return nil
}

// confirmed decides a confirm before it moves the order: true when the order is confirmed already (a confirm again is a
// no-op), [ErrStockReleasePending] while a return to quotation's release is not answered, [ErrInvalid] without a
// reservation request.
func (o *Order) confirmed(reservationRequestID string) (bool, error) {
	if o.stockReleaseRequestID != "" {
		return false, ErrStockReleasePending
	}
	if o.state != StateConfirmed && strings.TrimSpace(reservationRequestID) == "" {
		return false, fmt.Errorf("%w: a confirm names its reservation request", ErrInvalid)
	}
	return o.state == StateConfirmed, nil
}

// ReservationRequestID is the request the order's stock was reserved under by its confirm ("" before a confirm, or
// after a return to quotation released it).
func (o *Order) ReservationRequestID() string { return o.reservationRequestID }

// StockReleasePending is the release a return to quotation asked Inventory for, and when, while Inventory has not
// answered it ("" and nil when none is waiting). A confirm waits for it (ADR 0086 §5: pending is visible).
func (o *Order) StockReleasePending() (requestID string, since *time.Time) {
	return o.stockReleaseRequestID, o.stockReleaseRequestedAt
}

// StockReleased takes Inventory's answer to the release requestID: when it is the release the order waits for, the
// wait ends and a confirm may run again; any other answer (a stale one of an earlier return, or a redelivery) changes
// nothing and false is returned.
func (o *Order) StockReleased(requestID string) bool {
	if requestID == "" || o.stockReleaseRequestID != requestID {
		return false
	}
	o.stockReleaseRequestID, o.stockReleaseRequestedAt, o.stockReleaseAsk = "", nil, StockReleaseAsk{}
	return true
}

// MarkPacked transitions confirmed → packed, only while Inventory holds the order's stock ([ErrStockNotHeld]).
func (o *Order) MarkPacked(actor memberid.ID, now time.Time) error {
	if err := o.advanceWithStock(StatePacked, actor, now); err != nil {
		return err
	}
	if o.packedAt == nil {
		o.packedAt = &now
	}
	return nil
}

// advanceWithStock is [Order.advance] for a step that needs the confirmed order's goods on hold.
func (o *Order) advanceWithStock(to State, actor memberid.ID, now time.Time) error {
	if o.state == StateConfirmed && o.stock.state != StockHeld {
		return ErrStockNotHeld
	}
	return o.advance(to, actor, now)
}

// AttachInvoice transitions packed → invoiced and links invoiceID — the FK to
// the freshly-allocated invoice aggregate (which owns the gapless number).
func (o *Order) AttachInvoice(invoiceID string, actor memberid.ID, now time.Time) error {
	if err := o.advanceToInvoiced(invoiceID, actor, now); err != nil {
		return err
	}
	o.invoiceID = invoiceID
	o.invoicedAt = stampedOnce(o.invoicedAt, now)
	return nil
}

// advanceToInvoiced refuses an empty invoice id, then takes the packed → invoiced step.
func (o *Order) advanceToInvoiced(invoiceID string, actor memberid.ID, now time.Time) error {
	if strings.TrimSpace(invoiceID) == "" {
		return fmt.Errorf("%w: invoice_id required", ErrInvalid)
	}
	return o.advance(StateInvoiced, actor, now)
}

// stampedOnce keeps an instant already stamped and stamps now otherwise.
func stampedOnce(at *time.Time, now time.Time) *time.Time {
	if at != nil {
		return at
	}
	return &now
}

// AttachConsignment links the consignment-note ID. The note lives in the Dispatch
// schema; Order stores the FK as text (cross-schema reference). Linking changes no
// state: the order stays where it is until the goods leave, which is [Order.ConfirmDispatch]
// (review G2g: a note created in the warehouse is not a shipment).
//
// Replay-tolerant (at-least-once saga delivery): re-attaching the SAME consignment is a
// no-op regardless of how far the order has advanced since (delivered/complete included).
// Attaching a DIFFERENT consignment when one is already linked is ErrInvalid — Dispatch
// enforces one note per order, so a second ID is a producer bug, never a legitimate
// replacement.
func (o *Order) AttachConsignment(consignmentID string) error {
	consignmentID = strings.TrimSpace(consignmentID)
	replay, err := o.checkConsignmentLink(consignmentID)
	if err != nil || replay {
		return err
	}
	o.consignmentNoteID = consignmentID
	return nil
}

// checkConsignmentLink answers whether consignmentID is already the linked note (a replay) or
// refuses a blank id and a second, different note.
func (o *Order) checkConsignmentLink(consignmentID string) (replay bool, err error) {
	if consignmentID == "" {
		return false, fmt.Errorf("%w: consignment_id required", ErrInvalid)
	}
	if o.consignmentNoteID != "" && o.consignmentNoteID != consignmentID {
		return false, fmt.Errorf("%w: consignment %s already attached", ErrInvalid, o.consignmentNoteID)
	}
	return o.consignmentNoteID == consignmentID, nil
}

// advanceDispatched is the one edge into dispatched: the state moves (with its event) and dispatchedAt is
// stamped once.
func (o *Order) advanceDispatched(actor memberid.ID, now time.Time) error {
	if err := o.advance(StateDispatched, actor, now); err != nil {
		return err
	}
	if o.dispatchedAt == nil {
		o.dispatchedAt = &now
	}
	return nil
}

// StartDispatch locks an invoiced order for a dispatch attempt: invoiced → dispatching. While
// dispatching, cancel is refused ([ErrDispatchInProgress]). Not idempotent: any other state is
// [ErrInvalidTransition] (the dispatch-request ledger answers a repeated request, not the order).
func (o *Order) StartDispatch(actor memberid.ID, now time.Time) error {
	if o.state != StateInvoiced {
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, o.state, StateDispatching)
	}
	return o.advance(StateDispatching, actor, now)
}

// ConfirmDispatch completes the attempt once the stock shipped: dispatching → dispatched, stamping
// dispatchedAt and attaching the consignment note. Any other state is [ErrInvalidTransition].
func (o *Order) ConfirmDispatch(consignmentNoteID string, actor memberid.ID, now time.Time) error {
	if err := o.fromDispatching(StateDispatched); err != nil {
		return err
	}
	if err := o.AttachConsignment(consignmentNoteID); err != nil {
		return err
	}
	return o.advanceDispatched(actor, now)
}

// fromDispatching is the guard of both edges out of dispatching: any other state is [ErrInvalidTransition].
func (o *Order) fromDispatching(to State) error {
	if o.state != StateDispatching {
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, o.state, to)
	}
	return nil
}

// ReverseDispatch is the saga's compensation: Inventory refused, so dispatching → invoiced and the
// order can be dispatched again. Any other state is [ErrInvalidTransition].
func (o *Order) ReverseDispatch(actor memberid.ID, now time.Time) error {
	if err := o.fromDispatching(StateInvoiced); err != nil {
		return err
	}
	if actor == "" {
		return fmt.Errorf("%w: actor required", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	o.state = StateInvoiced
	o.recordEvent(AdvancedEvent{
		OrderID: o.id, TenantID: o.tenantID, PriorState: StateDispatching, NewState: StateInvoiced,
		TransitionedAt: now, TransitionedByMembership: actor,
	})
	return nil
}

// MarkComplete transitions delivered → complete. The calling command handler
// gates this on the FullPayment aggregate confirming the balance is paid.
func (o *Order) MarkComplete(actor memberid.ID, now time.Time) error {
	if err := o.advance(StateComplete, actor, now); err != nil {
		return err
	}
	if o.completedAt == nil {
		o.completedAt = &now
	}
	return nil
}

// Cancel transitions any non-terminal state → cancelled with reason. The
// cancel-time state decides which compensation subscribers fire (ADR 0063 §4).
// Idempotent on self.
//
// money is the person's choice for the money on the order ("" when none is on it; [CheckMoneyChoice] is the caller's
// check against the money it measured) and is stored; refund is how a refunded order's money is paid back, never
// order state: it travels in the [CancelledEvent] to the settlement. actor is the membership the order moves with (an
// operator's session membership included); operatorPersonID is LeadKart's operator person when staff cancel inside the
// company's operator scope, else "" (the settlement's author pair).
func (o *Order) Cancel(reason string, money MoneyChoice, refund *RefundInstruction, actor memberid.ID, operatorPersonID string, now time.Time) error {
	if o.state == StateCancelled {
		return nil
	}
	if err := o.CheckCancel(); err != nil {
		return err
	}
	reason, err := cancelInput(reason, money, refund, actor, operatorPersonID, now)
	if err != nil {
		return err
	}
	o.cancelRequest = CancelRequest{PriorState: o.state, Refund: refund, By: actor, OperatorPersonID: operatorPersonID, RequestedAt: now}
	o.state = StateCancelled
	o.cancellationReason = reason
	o.cancelledAt = &now
	o.cancelMoney = money
	o.forgetStock()
	o.recordEvent(o.cancelledEvent())
	return nil
}

// cancelInput checks a cancel's input and returns its reason trimmed: 1 to [MaxCancellationReasonChars] characters, a
// money choice in the set or none, a refund instruction exactly with the choice to refund (its method and day named),
// an actor, an operator person that is a uuid when given, and the moment.
func cancelInput(reason string, money MoneyChoice, refund *RefundInstruction, actor memberid.ID, operatorPersonID string, now time.Time) (string, error) {
	reason, err := CheckCancellationReason(reason)
	if err != nil {
		return "", err
	}
	switch {
	case money != "" && !money.IsValid():
		return "", fmt.Errorf("%w: money choice %q", ErrInvalid, money)
	case (refund != nil) != (money == MoneyRefund):
		return "", fmt.Errorf("%w: a refund instruction goes with, and only with, the choice to refund", ErrInvalid)
	case refund != nil:
		if err := refund.check(); err != nil {
			return "", err
		}
	}
	if operatorPersonID != "" {
		if err := fieldcheck.UUID(ErrInvalid, "operator_person_id", operatorPersonID); err != nil {
			return "", err
		}
	}
	if err := requireActorAndTime(actor, now); err != nil {
		return "", err
	}
	return reason, nil
}

// advance is the shared transition primitive: validate (self-idempotent,
// terminal-guard, canAdvance), set state, emit AdvancedEvent.
func (o *Order) advance(target State, actor memberid.ID, now time.Time) error {
	if o.state == target {
		return nil // self-transition: idempotent no-op
	}
	if o.state.IsTerminal() {
		return fmt.Errorf("%w: cannot transition from terminal state %s", ErrInvalidTransition, o.state)
	}
	if !canAdvance(o.state, target) {
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, o.state, target)
	}
	if actor == "" {
		return fmt.Errorf("%w: actor required", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	priorState := o.state
	o.state = target
	o.recordEvent(AdvancedEvent{
		OrderID:                  o.id,
		TenantID:                 o.tenantID,
		PriorState:               priorState,
		NewState:                 target,
		TransitionedAt:           now,
		TransitionedByMembership: actor,
	})
	return nil
}

// ----- Events --------------------------------------------------------------

// PullEvents drains and returns the recorded domain events.
func (o *Order) PullEvents() []Event {
	if len(o.events) == 0 {
		return nil
	}
	out := o.events
	o.events = nil
	return out
}

func (o *Order) recordEvent(e Event) { o.events = append(o.events, e) }

// CheckCancel is the order's own refusal of a cancel, known before anything else is read: a dispatching order is
// [ErrDispatchInProgress] (the dispatch must settle first), a dispatched, delivered or complete one
// [ErrInvalidTransition] (the goods left: they come back on a return, with its credit note); any other state may be
// cancelled (a cancelled one again is [Order.Cancel]'s no-op). It changes nothing.
func (o *Order) CheckCancel() error { return o.state.CheckCancel() }

// CheckCancel is the refusal of a cancel from state s (see [Order.CheckCancel]), for a reader that has the state only.
func (s State) CheckCancel() error {
	switch s {
	case StateDispatching:
		return ErrDispatchInProgress
	case StateDispatched, StateDelivered, StateComplete:
		return fmt.Errorf("%w: cannot cancel a %s order: take the goods back with a credit note", ErrInvalidTransition, s)
	}
	return nil
}

// CheckCancellationReason is a cancel's reason, trimmed, or its refusal ([ErrInvalid]: empty, or past
// [MaxCancellationReasonChars] characters, the DB CHECK). Pure: a writer runs it before it reads or locks anything.
func CheckCancellationReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", fmt.Errorf("%w: cancellation reason required", ErrInvalid)
	}
	if err := textlimit.Chars("reason", reason, MaxCancellationReasonChars); err != nil { // DB CHECK length() <= 1000
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return reason, nil
}
