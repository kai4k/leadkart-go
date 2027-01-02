// Package subscribers turns other modules' events into analytics facts. It is the only writer of the
// rep activity read model.
package subscribers

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/analytics/app/command"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// Idempotent by noop-on-replay: a fact's key is the source record's identity and the
// insert ignores one already stored, so a redelivered or replayed event changes nothing.

// FactsSubscriber records what each event says happened.
type FactsSubscriber struct{ record command.RecordFactsHandler }

// NewFactsSubscriber wires the subscriber.
func NewFactsSubscriber(record command.RecordFactsHandler) *FactsSubscriber {
	return &FactsSubscriber{record: record}
}

// save records the facts under the envelope's tenant; a payload naming another tenant is refused.
func (s *FactsSubscriber) save(ctx context.Context, claim uuid.UUID, facts ...activity.Fact) error {
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != claim.String() {
		return messaging.NonRetryable(fmt.Errorf("analytics facts: envelope tenant %q does not match payload tenant %s", envelope, claim))
	}
	if err := s.record.Handle(ctx, command.RecordFactsCommand{TenantID: envelope, Facts: facts}); err != nil {
		return fmt.Errorf("analytics facts: %w", err)
	}
	return nil
}

func id(u uuid.UUID) string {
	if u == uuid.Nil {
		return ""
	}
	return u.String()
}

// at makes a key for something that can happen more than once to one record.
func at(key string, when time.Time) string {
	return key + ":" + strconv.FormatInt(when.UnixMicro(), 10)
}

// booking is the key of one confirmation of an order, which a reopen undoes.
func booking(orderID, reservationRequestID string, when time.Time) string {
	if reservationRequestID == "" {
		return at(orderID, when)
	}
	return orderID + ":" + reservationRequestID
}

// CallLogged records a call.
func (s *FactsSubscriber) CallLogged(ctx context.Context, e *crmevents.CrmCallLoggedV1) error {
	f := activity.Fact{Kind: activity.KindCall, Key: e.CallID.String(), At: e.OccurredAtUTC,
		MemberID: id(e.LoggedByMembershipID), RefID: id(e.LeadID)}
	if e.Connected {
		f.Detail = activity.DetailConnected
	}
	return s.save(ctx, e.TenantIDClaim, f)
}

// StageChanged records that the member worked the lead.
func (s *FactsSubscriber) StageChanged(ctx context.Context, e *crmevents.CrmLeadStageChangedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindStageTouch, Key: at(e.LeadID.String(), e.OccurredAtUTC), At: e.OccurredAtUTC,
		MemberID: id(e.ChangedByMembershipID), RefID: id(e.LeadID)})
}

// LeadAssigned records who holds the lead from now on.
func (s *FactsSubscriber) LeadAssigned(ctx context.Context, e *crmevents.CrmLeadAssignedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindAssigned,
		Key: e.LeadID.String() + ":" + strconv.FormatInt(e.AssignmentVersion, 10), At: e.OccurredAtUTC,
		MemberID: id(e.AssigneeMembershipID), RefID: id(e.LeadID), PartyID: id(e.LeadID)})
}

// LeadsRegistered records new leads and the purchases they came from.
func (s *FactsSubscriber) LeadsRegistered(ctx context.Context, e *crmevents.LeadsRegisteredV1) error {
	facts := make([]activity.Fact, 0, len(e.Items))
	for _, l := range e.Items {
		facts = append(facts, activity.Fact{Kind: activity.KindRegistered, Key: l.LeadID.String(), At: e.OccurredAtUTC,
			RefID: id(l.LeadID), PartyID: id(l.LeadID), Detail: e.Source})
		if l.PurchaseID != uuid.Nil {
			facts = append(facts, attached(l.PurchaseID, l.LeadID, e.OccurredAtUTC))
		}
	}
	return s.save(ctx, e.TenantIDClaim, facts...)
}

func attached(purchase, lead uuid.UUID, when time.Time) activity.Fact {
	return activity.Fact{Kind: activity.KindPurchaseAttached, Key: purchase.String() + ":" + lead.String(), At: when,
		RefID: id(purchase), PartyID: id(lead)}
}

// PurchaseAttached records a bought lead merged into an existing one.
func (s *FactsSubscriber) PurchaseAttached(ctx context.Context, e *crmevents.CrmPurchaseAttachedV1) error {
	return s.save(ctx, e.TenantIDClaim, attached(e.PurchaseID, e.LeadID, e.OccurredAtUTC))
}

// LeadConverted records a conversion.
func (s *FactsSubscriber) LeadConverted(ctx context.Context, e *crmevents.CrmLeadConvertedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindConverted, Key: e.LeadID.String(), At: e.OccurredAtUTC,
		MemberID: id(e.ConvertedByMembershipID), RefID: id(e.LeadID)})
}

// LeadLost records a lost lead.
func (s *FactsSubscriber) LeadLost(ctx context.Context, e *crmevents.CrmLeadLostV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindLost, Key: at(e.LeadID.String(), e.OccurredAtUTC), At: e.OccurredAtUTC,
		MemberID: id(e.LostByMembershipID), RefID: id(e.LeadID)})
}

// ReminderCreated records a follow-up on its due instant.
func (s *FactsSubscriber) ReminderCreated(ctx context.Context, e *crmevents.CrmReminderCreatedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindReminder, Key: e.ReminderID.String(), At: e.DueAtUTC,
		MemberID: id(e.AssignedToMembershipID), RefID: id(e.ReminderID)})
}

// ReminderDone records a follow-up done.
func (s *FactsSubscriber) ReminderDone(ctx context.Context, e *crmevents.CrmReminderMarkedSentV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindReminderDone, Key: e.ReminderID.String(), At: e.OccurredAtUTC,
		MemberID: id(e.MarkedByMembershipID), RefID: id(e.ReminderID)})
}

// ReminderCancelled records a follow-up called off.
func (s *FactsSubscriber) ReminderCancelled(ctx context.Context, e *crmevents.CrmReminderCancelledV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindReminderCancelled, Key: e.ReminderID.String(), At: e.OccurredAtUTC,
		MemberID: id(e.CancelledByMembershipID), RefID: id(e.ReminderID)})
}

// ReminderReassigned records a follow-up's new owner.
func (s *FactsSubscriber) ReminderReassigned(ctx context.Context, e *crmevents.CrmReminderReassignedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindReminderReassigned, Key: at(e.ReminderID.String(), e.OccurredAtUTC),
		At: e.OccurredAtUTC, MemberID: id(e.NewAssigneeMembershipID), RefID: id(e.ReminderID), Amount: e.OccurredAtUTC.UnixMicro()})
}

// ReminderRescheduled records a follow-up's new due instant.
func (s *FactsSubscriber) ReminderRescheduled(ctx context.Context, e *crmevents.CrmReminderRescheduledV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindReminderRescheduled, Key: at(e.ReminderID.String(), e.OccurredAtUTC),
		At: e.ToDueAt, MemberID: id(e.By), RefID: id(e.ReminderID), Amount: e.OccurredAtUTC.UnixMicro()})
}

// TaskCompleted records a task done, for the assignee when a reviewer completed it.
func (s *FactsSubscriber) TaskCompleted(ctx context.Context, e *tasksevents.WorkItemCompletedV1) error {
	member := e.CreditedMembershipID
	if member == uuid.Nil {
		member = e.ActorID
	}
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindTaskDone, Key: e.WorkItemID.String(), At: e.OccurredAtUTC,
		MemberID: id(member), RefID: id(e.WorkItemID)})
}

// QuotationCreated records a quotation.
func (s *FactsSubscriber) QuotationCreated(ctx context.Context, e *ordersevents.QuotationCreatedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindQuotation, Key: e.QuotationID, At: e.CreatedAtUTC,
		MemberID: e.CreatedByMembershipID, RefID: e.QuotationID, PartyID: e.CustomerLeadID})
}

// OrderConfirmed records a booking for the order's seller.
func (s *FactsSubscriber) OrderConfirmed(ctx context.Context, e *ordersevents.OrderConfirmedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindOrderBooked,
		Key: booking(e.OrderID, e.ReservationRequestID, e.ConfirmedAtUTC), At: e.ConfirmedAtUTC,
		MemberID: e.SellerMembershipID, RefID: e.OrderID, PartyID: e.CustomerLeadID, Amount: e.GrandTotalPaise})
}

// OrderReopened undoes a booking.
func (s *FactsSubscriber) OrderReopened(ctx context.Context, e *ordersevents.OrderReopenedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindOrderReopened,
		Key: booking(e.OrderID, e.ReservationRequestID, e.ReopenedAtUTC), At: e.ReopenedAtUTC,
		MemberID: e.ByMembershipID, RefID: e.OrderID})
}

// OrderCancelled records a cancelled order, whose bookings no longer count.
func (s *FactsSubscriber) OrderCancelled(ctx context.Context, e *ordersevents.OrderCancelledV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindOrderCancelled, Key: e.OrderID, At: e.CancelledAtUTC,
		MemberID: e.CancelledByMembership, RefID: e.OrderID})
}

// OrderPacked records a packed order.
func (s *FactsSubscriber) OrderPacked(ctx context.Context, e *ordersevents.OrderPackedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindOrderPacked, Key: at(e.OrderID, e.PackedAtUTC), At: e.PackedAtUTC,
		MemberID: e.PackedByMembershipID, RefID: e.OrderID})
}

// OrderDispatched records a dispatched order.
func (s *FactsSubscriber) OrderDispatched(ctx context.Context, e *ordersevents.OrderDispatchedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindOrderDispatched, Key: at(e.OrderID.String(), e.OccurredAtUTC), At: e.OccurredAtUTC,
		MemberID: id(e.DispatchedByMembership), RefID: id(e.OrderID)})
}

// InvoiceIssued records invoiced value, before tax.
func (s *FactsSubscriber) InvoiceIssued(ctx context.Context, e *ordersevents.InvoiceIssuedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindInvoice, Key: e.InvoiceID, At: e.IssuedAtUTC,
		MemberID: e.IssuedByMembershipID, RefID: e.OrderID, PartyID: e.CustomerLeadID, Amount: e.TaxablePaise})
}

// CreditNoteIssued records credited value, before tax.
func (s *FactsSubscriber) CreditNoteIssued(ctx context.Context, e *ordersevents.CreditNoteIssuedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindCreditNote, Key: e.CreditNoteID, At: e.IssuedAtUTC,
		MemberID: e.IssuedByMembershipID, RefID: e.OrderID, PartyID: e.CustomerLeadID, Amount: e.TaxableValuePaise})
}

// ReceiptRecorded records money received, on the day it was received.
func (s *FactsSubscriber) ReceiptRecorded(ctx context.Context, e *ordersevents.ReceiptRecordedV2) error {
	day, err := time.Parse(time.DateOnly, e.ReceivedOn)
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("analytics: receipt %s received_on: %w", e.ReceiptID, err))
	}
	// A receipt has a date and no time: it counts at noon of that day in the company's zone.
	at := expiry.DayStart(day, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes).Add(12 * time.Hour)
	f := activity.Fact{Kind: activity.KindReceipt, Key: e.ReceiptID, At: at,
		MemberID: e.ByMembershipID, RefID: e.OrderID, PartyID: e.CustomerLeadID, Amount: e.AmountPaise}
	if e.FromOrderID != "" {
		f.Detail = activity.DetailTransfer
	}
	return s.save(ctx, e.TenantIDClaim, f)
}

// ReceiptCancelled records a receipt that no longer counts.
func (s *FactsSubscriber) ReceiptCancelled(ctx context.Context, e *ordersevents.ReceiptCancelledV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindReceiptCancelled, Key: e.ReceiptID, At: e.OccurredAtUTC,
		MemberID: e.ByMembershipID, RefID: e.OrderID, PartyID: e.CustomerLeadID})
}

func cheque(paymentID string, presentation int) string {
	return paymentID + ":" + strconv.Itoa(presentation)
}

// ChequePaid records an order paid by cheque.
func (s *FactsSubscriber) ChequePaid(ctx context.Context, e *ordersevents.OrderPaidByChequeV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindChequePaid, Key: cheque(e.PaymentID, e.Presentation), At: e.PaidAtUTC,
		MemberID: e.ByMembershipID, RefID: e.OrderID, Amount: e.AmountPaise})
}

// ChequeReturned takes a returned cheque out of the collections.
func (s *FactsSubscriber) ChequeReturned(ctx context.Context, e *ordersevents.ChequePaymentReturnedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindChequeReturned, Key: cheque(e.PaymentID, e.Presentation), At: e.ReturnedAtUTC,
		MemberID: e.ByMembershipID, RefID: e.OrderID})
}

// AdvanceRefunded records money given back.
func (s *FactsSubscriber) AdvanceRefunded(ctx context.Context, e *ordersevents.AdvanceRefundedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindAdvanceRefunded, Key: e.RefundID, At: e.OccurredAtUTC,
		RefID: e.OrderID, PartyID: e.CustomerLeadID, Amount: e.AmountPaise})
}

// AdvanceRefundReversed records a refund undone.
func (s *FactsSubscriber) AdvanceRefundReversed(ctx context.Context, e *ordersevents.AdvanceRefundReversedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindAdvanceRefundReversed, Key: e.ReversalID, At: e.OccurredAtUTC,
		MemberID: e.ReversedByMembershipID, RefID: e.RefundID, PartyID: e.CustomerLeadID, Amount: e.AmountPaise})
}

// CreditApplied records credit set against what a customer owed.
func (s *FactsSubscriber) CreditApplied(ctx context.Context, e *ordersevents.CreditAppliedV1) error {
	facts := make([]activity.Fact, 0, len(e.Items))
	for _, i := range e.Items {
		facts = append(facts, activity.Fact{Kind: activity.KindCreditApplied, Key: i.ApplicationID, At: e.OccurredAtUTC,
			RefID: i.TargetID, PartyID: e.CustomerLeadID, Amount: i.AmountPaise, Detail: i.TargetKind})
	}
	return s.save(ctx, e.TenantIDClaim, facts...)
}

// CreditReversed records an application undone.
func (s *FactsSubscriber) CreditReversed(ctx context.Context, e *ordersevents.CreditApplicationReversedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindCreditReversed, Key: e.ReversalID, At: e.OccurredAtUTC,
		RefID: e.TargetID, PartyID: e.CustomerLeadID, Amount: e.AmountPaise, Detail: e.TargetKind})
}

// LeadPurchased records a lead bought on the marketplace.
func (s *FactsSubscriber) LeadPurchased(ctx context.Context, e *platformevents.LeadPurchasedV1) error {
	return s.save(ctx, e.TenantIDClaim, activity.Fact{Kind: activity.KindLeadPurchased, Key: e.PurchaseID, At: e.PurchasedAt,
		MemberID: e.PurchasedByMembershipID, RefID: e.PurchaseID, Amount: e.AmountPaisa, Detail: e.Tier})
}
