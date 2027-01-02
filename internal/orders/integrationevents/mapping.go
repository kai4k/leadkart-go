package integrationevents

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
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
		return orderCancelled(e)

	// CreatedEvent + AdvancedEvent carry no cross-module payload on their own —
	// the enriched OrderConfirmedV1 / OrderPackedV1 are published by the
	// confirming / packing commands. Suppress the bare events.
	case order.CreatedEvent, order.AdvancedEvent:
		return nil, nil //nolint:nilnil // intentional suppression — enriched events (OrderConfirmedV1/OrderPackedV1) emitted directly by the command

	// ----- Quotation --------------------------------------------------------
	// Only the making of a quotation leaves the module; the Order side reads the approved
	// quotation directly at Order creation.
	case quotation.CreatedEvent:
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		return QuotationCreatedV1{
			QuotationID: e.QuotationID.String(), TenantIDClaim: tid, CustomerLeadID: e.CustomerLeadID.String(),
			CreatedByMembershipID: e.CreatedByMembershipID.String(), CreatedAtUTC: e.CreatedAt.UTC(),
		}, nil

	case quotation.RevisedEvent, quotation.ApprovedEvent, quotation.RejectedEvent:
		return nil, nil //nolint:nilnil // intentional suppression — quotation lifecycle is intra-module

	// ----- Target plan -------------------------------------------------------
	case targetplan.SetEvent:
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		return TargetPlanSetV1{
			TenantIDClaim: tid, PlanID: string(e.PlanID), MembershipID: e.MembershipID.String(), Period: e.Period.String(),
			ValuePaise: e.ValuePaise, PreviousValuePaise: e.PreviousValuePaise, MemberActive: e.MemberActive,
			Version: e.Version, ChangedByMembershipID: e.ChangedBy.String(), SetAtUTC: e.At.UTC(),
		}, nil

	// ----- Approvals and write-offs (the outbox is their audit, ADR 0027) ---
	case approval.RequestedEvent:
		r := e.Request
		tid, err := parseUUID("tenant_id", r.TenantID.String())
		if err != nil {
			return nil, err
		}
		return ApprovalRequestedV1{
			RequestID: r.ID.String(), TenantIDClaim: tid, Kind: string(r.Kind),
			QuotationID: r.Subject.QuotationID, RevisionNumber: r.Subject.RevisionNumber,
			OrderID: r.Subject.OrderID, InvoiceID: r.Subject.InvoiceID,
			RequestedValue: r.RequestedValue, LimitAtRequest: r.LimitAtRequest,
			Requester: r.Requester.String(), RequesterRank: r.RequesterRank, Ref: r.Subject.Ref,
			RequestedAtUTC: r.At.UTC(),
		}, nil
	case approval.DecidedEvent:
		r := e.Request
		tid, err := parseUUID("tenant_id", r.TenantID.String())
		if err != nil {
			return nil, err
		}
		return ApprovalDecidedV1{
			RequestID: r.ID.String(), TenantIDClaim: tid, Kind: string(r.Kind), State: string(r.State),
			QuotationID: r.Subject.QuotationID, OrderID: r.Subject.OrderID, RequestedValue: r.RequestedValue,
			Requester: r.Requester.String(), DecidedBy: r.DecidedBy.String(), DecisionReason: r.DecisionReason,
			WriteOffID: r.WriteOffID, Ref: r.Subject.Ref, DecidedAtUTC: r.At.UTC(),
		}, nil
	case writeoff.PostedEvent:
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		return WriteOffPostedV1{
			WriteOffID: e.WriteOffID.String(), TenantIDClaim: tid, OrderID: e.OrderID,
			InvoiceID: e.InvoiceID, NumberSeq: e.NumberSeq, AmountPaise: e.AmountPaise,
			ApprovalRequestID: e.ApprovalRequestID, IssuedBy: e.IssuedBy.String(), IssuedAtUTC: e.IssuedAt.UTC(),
		}, nil
	case writeoff.ReversedEvent:
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		return WriteOffReversedV1{
			WriteOffID: e.WriteOffID.String(), ReversalID: e.ReversalID.String(), TenantIDClaim: tid,
			OrderID: e.OrderID, InvoiceID: e.InvoiceID, NumberSeq: e.NumberSeq, AmountPaise: e.AmountPaise,
			ReversedBy: e.By.String(), ReversedAtUTC: e.At.UTC(),
		}, nil

	default:
		if ev, known, err := fromChequeEvent(d); known {
			return ev, err // nil for the intra-module cheque events
		}
		if ev, known, err := fromCreditEvent(d); known {
			return ev, err // nil for the receipt's token steps
		}
		if ev, known, err := fromTokenDrivenEvent(d); known {
			return ev, err
		}
		panic(fmt.Sprintf("orders integrationevents: unmapped domain event %T", d))
	}
}

// fromChequeEvent maps the cheque register's domain events; known is false for any other type. Eight
// cheque events cross modules (Tasks and Notifications react to a bounce and a notice, and a
// settlement, a filed complaint or a re-presentation closes the bounce's follow-ups); the allocation
// and hand-back events are intra-module (nil, known).
func fromChequeEvent(d any) (ev Event, known bool, err error) {
	switch e := d.(type) {
	case cheque.RecordedEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeRecordedV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			AmountPaise: e.AmountPaise, PostDated: e.PostDated, RecordedAtUTC: e.OccurredAt().UTC(),
		}, true, nil
	case cheque.DepositedEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeDepositedV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, DepositedAtUTC: e.OccurredAt().UTC(),
		}, true, nil
	case cheque.ClearedEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeClearedV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			AmountPaise: e.AmountPaise, ClearedAtUTC: e.OccurredAt().UTC(),
		}, true, nil
	case cheque.BouncedEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeBouncedV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, Reason: string(e.Reason), S138Eligible: e.S138Eligible, AmountPaise: e.AmountPaise,
			MemoReceivedOn: e.MemoReceivedOn.UTC(), BouncedAtUTC: e.OccurredAt().UTC(),
			RecordedByMembershipID: e.By.String(), AfterClearance: e.AfterClearance,
		}, true, nil
	case cheque.NoticeSentEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeNoticeSentV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, SentOn: e.SentOn.UTC(), ServedOn: e.ServedOn, RecordedByMembershipID: e.By.String(),
		}, true, nil
	case cheque.SettledEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeSettledV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, SettledOn: e.SettledOn.UTC(), RecordedByMembershipID: e.By.String(),
		}, true, nil
	case cheque.ComplaintFiledEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeComplaintFiledV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, FiledOn: e.FiledOn.UTC(), RecordedByMembershipID: e.By.String(),
		}, true, nil
	case cheque.RepresentedEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		return ChequeRepresentedV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(),
			Presentation: e.Presentation, BouncedPresentation: e.BouncedPresentation, RepresentedAtUTC: e.OccurredAt().UTC(),
			RecordedByMembershipID: e.By.String(),
		}, true, nil
	case cheque.AllocatedEvent, cheque.ReturnedToDrawerEvent, cheque.DepositUndoneEvent, cheque.ClearanceUndoneEvent:
		return nil, true, nil // intentional suppression — intra-module cheque events
	default:
		return fromChequeUndoEvent(d)
	}
}

// fromChequeUndoEvent maps the undo of a cheque step that crosses modules (Tasks opens the follow-up again).
func fromChequeUndoEvent(d any) (ev Event, known bool, err error) {
	switch e := d.(type) {
	case cheque.SettlementUndoneEvent:
		tid, err := parseUUID("tenant_id", e.Tenant().String())
		if err != nil {
			return nil, true, err
		}
		r := e.Return
		return ChequeSettlementUndoneV1{
			ChequeID: e.Cheque().String(), TenantIDClaim: tid, CustomerLeadID: e.Customer(), Presentation: r.Presentation,
			Reason: string(r.Reason), S138Eligible: r.S138Eligible, MemoReceivedOn: r.MemoReceivedOn.UTC(),
			NoticeSentOn: r.NoticeSentOn, NoticeServedOn: r.NoticeServedOn, ComplaintFiled: r.ComplaintFiledOn != nil,
			UndoneAtUTC: e.OccurredAt().UTC(), RecordedByMembershipID: r.RecordedBy.String(),
		}, true, nil
	default:
		return nil, false, nil
	}
}

// fromCreditEvent maps the customer money facts of apply credit (receipts, credit applications, advance refunds);
// known is false for any other type. The receipt's token steps (held, released, applied) are intra-module: the order's
// own events carry the saga across, and the receipt's state is the record.
func fromCreditEvent(d any) (ev Event, known bool, err error) {
	switch e := d.(type) {
	case receipt.Recorded:
		ev, err = receiptRecorded(e)
	case receipt.Cancelled:
		ev, err = receiptCancelled(e)
	case receipt.TokenHeld, receipt.TokenReleased, receipt.TokenApplied, receipt.TokenApplicationRetried:
		return nil, true, nil // intentional suppression — intra-module token-saga steps
	case creditapplication.Applied:
		ev, err = creditApplied(e)
	case creditapplication.Reversed:
		ev, err = creditApplicationReversed(e)
	case advancerefund.Refunded:
		ev, err = advanceRefunded(e)
	case advancerefund.Reversed:
		ev, err = advanceRefundReversed(e)
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// uuidField names one wire id a mapping checks: its name and value, and whether "" is allowed.
type uuidField struct {
	name, v  string
	optional bool
}

// checkUUIDs refuses the first field that is not a uuid ([ErrInvalidUUID]); an optional field may be "".
func checkUUIDs(fields ...uuidField) error {
	for _, f := range fields {
		if f.optional && f.v == "" {
			continue
		}
		if _, err := parseUUID(f.name, f.v); err != nil {
			return err
		}
	}
	return nil
}

func receiptRecorded(e receipt.Recorded) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"receipt_id", e.ReceiptID.String(), false}, uuidField{"customer_lead_id", e.CustomerLeadID, false},
		uuidField{"recorded_by_membership_id", e.By.MembershipID.String(), e.By.OperatorPersonID != ""},
		uuidField{"recorded_by_operator_person_id", e.By.OperatorPersonID, e.By.MembershipID != ""},
		uuidField{"by_membership_id", e.Actor.String(), e.OrderID == ""},
		uuidField{"order_id", e.OrderID, true},
		uuidField{"from_order_id", e.FromOrderID, true}); err != nil {
		return nil, err
	}
	return ReceiptRecordedV2{TenantIDClaim: tid, ReceiptID: e.ReceiptID.String(), Number: e.Number, CustomerLeadID: e.CustomerLeadID,
		AmountPaise: e.AmountPaise, OnAccountPaise: e.OnAccountPaise, OrderID: e.OrderID, FromOrderID: e.FromOrderID,
		ByMembershipID: e.Actor.String(), RecordedByMembershipID: e.By.MembershipID.String(), RecordedByOperatorPersonID: e.By.OperatorPersonID, OccurredAtUTC: e.At.UTC(),
		ReceivedOn: e.ReceivedOn.Format(time.DateOnly)}, nil
}

// receiptCancelled maps a cancel. by_membership_id is the actor the order's step moves the order with (required: a
// member's own membership, or an operator's session membership, F8); the author pair says who cancelled it. The person's
// word to the order travels with it: the choice, and for cancel_order the money choice, the refund instruction and the
// money they were shown.
func receiptCancelled(e receipt.Cancelled) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"receipt_id", e.ReceiptID.String(), false}, uuidField{"customer_lead_id", e.CustomerLeadID, false},
		uuidField{"by_membership_id", e.Actor.String(), false}, uuidField{"order_id", e.OrderID, true},
		uuidField{"cancelled_by_membership_id", e.By.MembershipID.String(), true},
		uuidField{"cancelled_by_operator_person_id", e.By.OperatorPersonID, true}); err != nil {
		return nil, err
	}
	f := e.ForOrder
	return ReceiptCancelledV1{TenantIDClaim: tid, ReceiptID: e.ReceiptID.String(), CustomerLeadID: e.CustomerLeadID, OrderID: e.OrderID,
		OrderChoice: string(f.Choice), OrderStateSeen: string(f.OrderStateSeen), Money: string(f.Money), Refund: refundInstruction(f.Refund), MoneySeenPaise: f.MoneySeenPaise,
		Reason: e.Reason, ByMembershipID: e.Actor.String(), CancelledByMembershipID: e.By.MembershipID.String(),
		CancelledByOperatorPersonID: e.By.OperatorPersonID, OccurredAtUTC: e.At.UTC()}, nil
}

// orderCancelled maps an order's cancel with the person's money choice, its refund instruction and the operator person
// who cancelled inside the company's scope (each omitted when there is none).
func orderCancelled(e order.CancelledEvent) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"order_id", e.OrderID.String(), false}, uuidField{"cancelled_by_membership_id", e.CancelledByMembership.String(), false},
		uuidField{"cancelled_by_operator_person_id", e.CancelledByOperatorPersonID, true}); err != nil {
		return nil, err
	}
	return OrderCancelledV1{OrderID: e.OrderID.String(), ReservationRequestID: e.ReservationRequestID, TenantIDClaim: tid, PriorState: e.PriorState.String(), Reason: e.Reason,
		Money: string(e.Money), Refund: refundInstruction(e.Refund), CancelledAtUTC: e.CancelledAt.UTC(),
		CancelledByMembership: e.CancelledByMembership.String(), CancelledByOperatorPersonID: e.CancelledByOperatorPersonID}, nil
}

// refundInstruction is the wire form of a refund instruction, nil for none. The day is a calendar date (UTC midnight).
func refundInstruction(r *order.RefundInstruction) *RefundInstruction {
	if r == nil {
		return nil
	}
	return &RefundInstruction{Method: r.Method, Reference: r.Reference, RefundedOn: r.RefundedOn.UTC()}
}

// creditApplied is one write's applications of one source, its items in the order the write named them.
func creditApplied(e creditapplication.Applied) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"customer_lead_id", e.PartyID, false}, uuidField{"source_id", e.SourceID, false}); err != nil {
		return nil, err
	}
	items := make([]CreditAppliedItem, 0, len(e.Items))
	for _, it := range e.Items {
		if err := checkUUIDs(uuidField{"application_id", it.ApplicationID.String(), false}, uuidField{"target_id", it.TargetID, false}); err != nil {
			return nil, err
		}
		items = append(items, CreditAppliedItem{ApplicationID: it.ApplicationID.String(), TargetKind: string(it.TargetKind), TargetID: it.TargetID,
			AmountPaise: it.AmountPaise})
	}
	return CreditAppliedV1{TenantIDClaim: tid, CustomerLeadID: e.PartyID, SourceKind: string(e.SourceKind), SourceID: e.SourceID, Items: items,
		OccurredAtUTC: e.At.UTC()}, nil
}

// creditApplicationReversed is the undoing of one application.
func creditApplicationReversed(e creditapplication.Reversed) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"customer_lead_id", e.PartyID, false}, uuidField{"application_id", e.ApplicationID.String(), false},
		uuidField{"reversal_id", e.ReversalID.String(), false}, uuidField{"source_id", e.SourceID, false},
		uuidField{"target_id", e.TargetID, false}); err != nil {
		return nil, err
	}
	return CreditApplicationReversedV1{TenantIDClaim: tid, CustomerLeadID: e.PartyID, ApplicationID: e.ApplicationID.String(),
		ReversalID: e.ReversalID.String(), SourceKind: string(e.SourceKind), SourceID: e.SourceID, TargetKind: string(e.TargetKind),
		TargetID: e.TargetID, AmountPaise: e.AmountPaise, Reason: e.Reason, OccurredAtUTC: e.At.UTC()}, nil
}

func advanceRefunded(e advancerefund.Refunded) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"refund_id", e.RefundID.String(), false}, uuidField{"receipt_id", e.ReceiptID.String(), false},
		uuidField{"customer_lead_id", e.CustomerLeadID, false}, uuidField{"order_id", e.OrderID, true}); err != nil {
		return nil, err
	}
	return AdvanceRefundedV1{TenantIDClaim: tid, RefundID: e.RefundID.String(), Number: e.Number, ReceiptID: e.ReceiptID.String(),
		CustomerLeadID: e.CustomerLeadID, OrderID: e.OrderID, AmountPaise: e.AmountPaise, RefundedOn: e.PaidOn.UTC(), OccurredAtUTC: e.At.UTC()}, nil
}

func advanceRefundReversed(e advancerefund.Reversed) (Event, error) {
	tid, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	if err := checkUUIDs(uuidField{"reversal_id", e.ReversalID.String(), false}, uuidField{"refund_id", e.RefundID.String(), false},
		uuidField{"receipt_id", e.ReceiptID.String(), false}, uuidField{"customer_lead_id", e.CustomerLeadID, false},
		uuidField{"reversed_by_membership_id", e.By.MembershipID.String(), true},
		uuidField{"reversed_by_operator_person_id", e.By.OperatorPersonID, true}); err != nil {
		return nil, err
	}
	return AdvanceRefundReversedV1{TenantIDClaim: tid, ReversalID: e.ReversalID.String(), RefundID: e.RefundID.String(), ReceiptID: e.ReceiptID.String(),
		CustomerLeadID: e.CustomerLeadID, AmountPaise: e.AmountPaise, Reason: e.Reason, ReversedByMembershipID: e.By.MembershipID.String(),
		ReversedByOperatorPersonID: e.By.OperatorPersonID, OccurredAtUTC: e.At.UTC()}, nil
}

// parseUUID parses s, returning ErrInvalidUUID on failure.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}

// fromTokenDrivenEvent maps the order events its token's money drives: the token moved to other money, and the order sent
// back to quotation (apply credit plan 2 T2, T8); known is false for any other type.
func fromTokenDrivenEvent(d any) (ev Event, known bool, err error) {
	switch e := d.(type) {
	case order.TokenMovedEvent:
		tID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, true, err
		}
		return OrderTokenMovedV1{
			TenantIDClaim: tID, OrderID: e.OrderID.String(),
			PriorTokenKind: string(e.Prior.Kind), PriorTokenID: e.Prior.ID, TokenKind: string(e.Token.Kind), TokenID: e.Token.ID,
			ByMembershipID: e.MovedByMembership.String(), MovedAtUTC: e.MovedAt.UTC(),
		}, true, nil
	case order.ReopenedEvent:
		oID, err := parseUUID("order_id", e.OrderID.String())
		if err != nil {
			return nil, true, err
		}
		tID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, true, err
		}
		return OrderReopenedV1{
			TenantIDClaim: tID, OrderID: oID.String(), ReservationRequestID: e.ReservationRequestID, ReleaseRequestID: e.ReleaseRequestID,
			PriorState: e.PriorState.String(), Reason: e.Reason, ByMembershipID: e.ReopenedByMembership.String(), ReopenedAtUTC: e.ReopenedAt.UTC(),
		}, true, nil
	case order.ReservationRetriedEvent:
		tID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, true, err
		}
		return OrderStockReservationRetriedV1{
			TenantIDClaim: tID, OrderID: e.OrderID.String(), ReservationRequestID: e.ReservationRequestID, Items: LineItems(e.Items),
			RetriedByMembershipID: e.RetriedBy.String(), RetriedAtUTC: e.RetriedAt.UTC(),
		}, true, nil
	}
	return nil, false, nil
}

// LineItems is the wire shape of an order's confirmed lines.
func LineItems(lines []quotation.LineItem) []OrderLineItem {
	items := make([]OrderLineItem, len(lines))
	for i, l := range lines {
		items[i] = OrderLineItem{
			ProductID: l.ProductID, SKU: l.SKU, Quantity: l.Quantity, UnitSalePaise: l.UnitSalePaise, GstRateBps: l.GstRateBps,
			FreeQuantity: l.FreeQuantity,
		}
	}
	return items
}
