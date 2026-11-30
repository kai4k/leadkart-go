package integrationevents

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// ErrInvalidUUID is returned when a domain ID string fails to parse as a UUID.
// Normally IMPOSSIBLE — aggregates validate IDs at construction — so this
// surfaces only if that validation is bypassed (programmer error).
var ErrInvalidUUID = errors.New("orders integrationevents: invalid uuid")

// FromDomainEvent translates a recognised Orders domain event into its
// canonical integration event, or (nil, nil) to SUPPRESS — the latter for
// events whose wire counterpart carries derived data the bare domain event
// cannot (OrderConfirmedV1 needs the line snapshot, OrderPackedV1 the carrier
// logistics); those are published directly by their command via the
// OutboxEnqueuer. The repository drain calls this for every pulled event.
//
// Panics on an UNKNOWN domain-event type — fail-loud (mirror of dispatch /
// platform): a new domain event must be taught here before it can ship.
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {

	// ----- Order ------------------------------------------------------------
	case order.CancelledEvent:
		oID, err := parseUUID("order_id", e.OrderID.String())
		if err != nil {
			return nil, err
		}
		tID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		actor, err := parseUUID("cancelled_by_membership_id", e.CancelledByMembership.String())
		if err != nil {
			return nil, err
		}
		return OrderCancelledV1{
			OrderID:               oID.String(),
			TenantID:              tID.String(),
			PriorState:            e.PriorState.String(),
			Reason:                e.Reason,
			CancelledAtUTC:        e.CancelledAt.UTC(),
			CancelledByMembership: actor.String(),
		}, nil

	// CreatedEvent + AdvancedEvent carry no cross-module payload on their own —
	// the enriched OrderConfirmedV1 / OrderPackedV1 are published by the
	// confirming / packing commands. Suppress the bare events.
	case order.CreatedEvent, order.AdvancedEvent:
		return nil, nil //nolint:nilnil // intentional suppression — enriched events (OrderConfirmedV1/OrderPackedV1) emitted directly by the command

	// ----- Quotation --------------------------------------------------------
	// Quotation lifecycle is intra-module (no cross-module consumer yet) — the
	// Order side reads the approved quotation directly at Order creation.
	case quotation.CreatedEvent, quotation.RevisedEvent,
		quotation.ApprovedEvent, quotation.RejectedEvent:
		return nil, nil //nolint:nilnil // intentional suppression — quotation lifecycle is intra-module

	// ----- Target plan -------------------------------------------------------
	case targetplan.SetEvent:
		return TargetPlanSetV1{
			TenantID: e.TenantID.String(), PlanID: e.PlanID, MembershipID: e.MembershipID.String(), Period: e.Period.String(),
			ValuePaise: e.ValuePaise, PreviousValuePaise: e.PreviousValuePaise, MemberActive: e.MemberActive,
			Version: e.Version, ChangedByMembershipID: e.ChangedBy.String(), SetAtUTC: e.At.UTC(),
		}, nil

	// ----- Approvals and write-offs (the outbox is their audit, ADR 0027) ---
	case approval.RequestedEvent:
		r := e.Request
		return ApprovalRequestedV1{
			RequestID: r.ID.String(), TenantID: r.TenantID.String(), Kind: string(r.Kind),
			QuotationID: r.Subject.QuotationID, RevisionNumber: r.Subject.RevisionNumber,
			OrderID: r.Subject.OrderID, InvoiceID: r.Subject.InvoiceID,
			RequestedValue: r.RequestedValue, LimitAtRequest: r.LimitAtRequest,
			Requester: r.Requester.String(), RequesterRank: r.RequesterRank, Ref: r.Subject.Ref,
			RequestedAtUTC: r.At.UTC(),
		}, nil
	case approval.DecidedEvent:
		r := e.Request
		return ApprovalDecidedV1{
			RequestID: r.ID.String(), TenantID: r.TenantID.String(), Kind: string(r.Kind), State: string(r.State),
			QuotationID: r.Subject.QuotationID, OrderID: r.Subject.OrderID, RequestedValue: r.RequestedValue,
			Requester: r.Requester.String(), DecidedBy: r.DecidedBy.String(), DecisionReason: r.DecisionReason,
			WriteOffID: r.WriteOffID, Ref: r.Subject.Ref, DecidedAtUTC: r.At.UTC(),
		}, nil
	case writeoff.PostedEvent:
		return WriteOffPostedV1{
			WriteOffID: e.WriteOffID.String(), TenantID: e.TenantID.String(), OrderID: e.OrderID,
			InvoiceID: e.InvoiceID, NumberSeq: e.NumberSeq, AmountPaise: e.AmountPaise,
			ApprovalRequestID: e.ApprovalRequestID, IssuedBy: e.IssuedBy.String(), IssuedAtUTC: e.IssuedAt.UTC(),
		}, nil

	default:
		if ev, known := fromChequeEvent(d); known {
			return ev, nil // nil for the intra-module cheque events
		}
		panic(fmt.Sprintf("orders integrationevents: unmapped domain event %T", d))
	}
}

// fromChequeEvent maps the cheque register's domain events; known is false for any other type. Eight
// cheque events cross modules (Tasks and Notifications react to a bounce and a notice, and a
// settlement, a filed complaint or a re-presentation closes the bounce's follow-ups); the allocation
// and hand-back events are intra-module (nil, known).
func fromChequeEvent(d any) (ev Event, known bool) {
	switch e := d.(type) {
	case cheque.RecordedEvent:
		return ChequeRecordedV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			AmountPaise: e.AmountPaise, PostDated: e.PostDated, RecordedAtUTC: e.OccurredAt().UTC(),
		}, true
	case cheque.DepositedEvent:
		return ChequeDepositedV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, DepositedAtUTC: e.OccurredAt().UTC(),
		}, true
	case cheque.ClearedEvent:
		return ChequeClearedV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			AmountPaise: e.AmountPaise, ClearedAtUTC: e.OccurredAt().UTC(),
		}, true
	case cheque.BouncedEvent:
		return ChequeBouncedV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, Reason: string(e.Reason), S138Eligible: e.S138Eligible, AmountPaise: e.AmountPaise,
			MemoReceivedOn: e.MemoReceivedOn.UTC(), BouncedAtUTC: e.OccurredAt().UTC(),
			RecordedByMembershipID: e.By.String(), AfterClearance: e.AfterClearance,
		}, true
	case cheque.NoticeSentEvent:
		return ChequeNoticeSentV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, SentOn: e.SentOn.UTC(), ServedOn: e.ServedOn, RecordedByMembershipID: e.By.String(),
		}, true
	case cheque.SettledEvent:
		return ChequeSettledV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, SettledOn: e.SettledOn.UTC(), RecordedByMembershipID: e.By.String(),
		}, true
	case cheque.ComplaintFiledEvent:
		return ChequeComplaintFiledV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, FiledOn: e.FiledOn.UTC(), RecordedByMembershipID: e.By.String(),
		}, true
	case cheque.RepresentedEvent:
		return ChequeRepresentedV1{
			ChequeID: e.Cheque().String(), TenantID: e.Tenant().String(), CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, BouncedPresentation: e.BouncedPresentation, RepresentedAtUTC: e.OccurredAt().UTC(),
			RecordedByMembershipID: e.By.String(),
		}, true
	case cheque.AllocatedEvent, cheque.ReturnedToDrawerEvent:
		return nil, true // intentional suppression — intra-module cheque events
	default:
		return nil, false
	}
}

// parseUUID parses s, returning ErrInvalidUUID on failure.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}
