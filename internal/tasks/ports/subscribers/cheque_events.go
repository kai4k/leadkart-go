package subscribers

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
)

// Handler names for the cheque subscribers — CI-stable. DO NOT rename.
const (
	HandlerChequeBounced          = "tasks.subscribers.ChequeBounced"
	HandlerChequeNoticeSent       = "tasks.subscribers.ChequeNoticeSent"
	HandlerChequeSettled          = "tasks.subscribers.ChequeSettled"
	HandlerChequeComplaintFiled   = "tasks.subscribers.ChequeComplaintFiled"
	HandlerChequeRepresented      = "tasks.subscribers.ChequeRepresented"
	HandlerChequeSettlementUndone = "tasks.subscribers.ChequeSettlementUndone"
)

// Idempotent by natural-key-precheck: dedup happens one call-frame down:
// command.AutoCreateChequeFollowUpHandler.Handle hits the partial-unique-index uq_tasks_source_open
// on (entity type, cheque id:presentation) and short-circuits with AlreadyExisted=true on replay; the
// auto-complete of a settlement or re-presentation is a no-op once the task is closed.

// Section 138 NI Act deadlines (cheque-deposits-design.md section 1): the demand notice goes out within
// 30 days of the bank's return memo; the drawer has 15 days from service to pay.
const (
	demandNoticeWindowDays = 30
	paymentWindowDays      = 15
	dateLayout             = "2 Jan 2006"

	sourceDemandNotice  = "cheque_demand_notice"
	sourcePaymentWindow = "cheque_payment_window"
)

// ChequeSubscriber turns the Orders cheque events into follow-up work items: a Section 138 bounce
// asks the member who recorded it to send the demand notice by its deadline; a notice that was
// served asks for the payment-due date and the complaint window. The leaver rules of the Tasks
// module cover both (a task follows its lead and its assignee).
type ChequeSubscriber struct {
	create       command.AutoCreateChequeFollowUpHandler
	autoComplete command.AutoCompleteBySourceHandler
}

// NewChequeSubscriber wires the subscriber.
func NewChequeSubscriber(create command.AutoCreateChequeFollowUpHandler, autoComplete command.AutoCompleteBySourceHandler) *ChequeSubscriber {
	return &ChequeSubscriber{create: create, autoComplete: autoComplete}
}

// returnSource names one bounce of a cheque, the source id of its legal follow-ups: a second bounce of the
// same cheque (after a re-presentation) gets its own tasks instead of being swallowed by the first's.
func returnSource(chequeID string, presentation int) string {
	return chequeID + ":" + strconv.Itoa(presentation)
}

// HandleBounced is the typed cqrs handler for orders.cheque_bounced.v1. Only a Section 138 eligible
// return needs a demand notice; a technical return (re-present it) needs no task.
func (h *ChequeSubscriber) HandleBounced(ctx context.Context, evt *ordersevents.ChequeBouncedV1) error {
	if !evt.S138Eligible || evt.RecordedByMembershipID == "" {
		return nil
	}
	due := evt.MemoReceivedOn.UTC().AddDate(0, 0, demandNoticeWindowDays)
	_, err := h.create.Handle(ctx, command.AutoCreateChequeFollowUpCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), SourceEntityType: sourceDemandNotice, ChequeID: returnSource(evt.ChequeID, evt.Presentation), LeadID: evt.CustomerLeadID,
		AssignedTo:  evt.RecordedByMembershipID,
		Title:       "Send the demand notice for a bounced cheque by " + due.Format(dateLayout),
		Description: "The bank returned the cheque (" + evt.Reason + "). Section 138: the demand notice must go out within 30 days of the return memo.",
		DueAt:       due,
	})
	if err != nil {
		return fmt.Errorf("tasks subscribers: cheque bounced: %w", err)
	}
	return nil
}

// HandleNoticeSent is the typed cqrs handler for orders.cheque_notice_sent.v1: the demand-notice task
// is done, and a served notice opens the 15-day payment window.
func (h *ChequeSubscriber) HandleNoticeSent(ctx context.Context, evt *ordersevents.ChequeNoticeSentV1) error {
	if evt.RecordedByMembershipID == "" {
		return nil
	}
	tid := tenancy.ID(evt.TenantIDClaim.String())
	source := returnSource(evt.ChequeID, evt.Presentation)
	if _, err := h.autoComplete.Handle(ctx, command.AutoCompleteBySourceCommand{
		TenantID: tid, SourceEntityType: sourceDemandNotice, SourceEntityID: source, ActorID: evt.RecordedByMembershipID,
	}); err != nil {
		return fmt.Errorf("tasks subscribers: cheque notice: complete the notice task: %w", err)
	}
	if evt.ServedOn == nil {
		return nil // no service date yet: no deadline to follow
	}
	// a corrected service date moves the deadline: the create replaces an open task whose due date differs
	paymentDue := evt.ServedOn.UTC().AddDate(0, 0, paymentWindowDays)
	if _, err := h.create.Handle(ctx, command.AutoCreateChequeFollowUpCommand{
		TenantID: tid, SourceEntityType: sourcePaymentWindow, ChequeID: source, LeadID: evt.CustomerLeadID, ReplaceOnNewDue: true,
		AssignedTo:  evt.RecordedByMembershipID,
		Title:       "Cheque payment due by " + paymentDue.Format(dateLayout) + "; the complaint window opens " + paymentDue.AddDate(0, 0, 1).Format(dateLayout),
		Description: "The demand notice was served on " + evt.ServedOn.UTC().Format(dateLayout) + ". If the drawer has not paid within 15 days, a complaint can be filed within one month after that.",
		DueAt:       paymentDue,
	}); err != nil {
		return fmt.Errorf("tasks subscribers: cheque notice: %w", err)
	}
	return nil
}

// closeLegalFollowUps completes the open demand-notice and payment-window tasks of one bounce.
func (h *ChequeSubscriber) closeLegalFollowUps(ctx context.Context, tenantID tenancy.ID, chequeID string, presentation int, actor string) error {
	for _, kind := range []string{sourceDemandNotice, sourcePaymentWindow} {
		if _, err := h.autoComplete.Handle(ctx, command.AutoCompleteBySourceCommand{
			TenantID: tenantID, SourceEntityType: kind, SourceEntityID: returnSource(chequeID, presentation), ActorID: actor,
		}); err != nil {
			return fmt.Errorf("complete the %s task: %w", kind, err)
		}
	}
	return nil
}

// HandleSettled is the typed cqrs handler for orders.cheque_settled.v1: the drawer paid, so the bounce's
// demand-notice and payment-window tasks are done.
func (h *ChequeSubscriber) HandleSettled(ctx context.Context, evt *ordersevents.ChequeSettledV1) error {
	if evt.RecordedByMembershipID == "" {
		return nil
	}
	if err := h.closeLegalFollowUps(ctx, tenancy.ID(evt.TenantIDClaim.String()), evt.ChequeID, evt.Presentation, evt.RecordedByMembershipID); err != nil {
		return fmt.Errorf("tasks subscribers: cheque settled: %w", err)
	}
	return nil
}

// HandleComplaintFiled is the typed cqrs handler for orders.cheque_complaint_filed.v1: the case went to
// court, so the bounce's follow-ups are done.
func (h *ChequeSubscriber) HandleComplaintFiled(ctx context.Context, evt *ordersevents.ChequeComplaintFiledV1) error {
	if evt.RecordedByMembershipID == "" {
		return nil
	}
	if err := h.closeLegalFollowUps(ctx, tenancy.ID(evt.TenantIDClaim.String()), evt.ChequeID, evt.Presentation, evt.RecordedByMembershipID); err != nil {
		return fmt.Errorf("tasks subscribers: cheque complaint filed: %w", err)
	}
	return nil
}

// HandleRepresented is the typed cqrs handler for orders.cheque_represented.v1: the cheque goes to the
// bank again, so the follow-ups of the bounce it came back from end (a new bounce opens its own).
func (h *ChequeSubscriber) HandleRepresented(ctx context.Context, evt *ordersevents.ChequeRepresentedV1) error {
	if evt.RecordedByMembershipID == "" {
		return nil
	}
	if err := h.closeLegalFollowUps(ctx, tenancy.ID(evt.TenantIDClaim.String()), evt.ChequeID, evt.BouncedPresentation, evt.RecordedByMembershipID); err != nil {
		return fmt.Errorf("tasks subscribers: cheque re-presented: %w", err)
	}
	return nil
}

// HandleSettlementUndone is the typed cqrs handler for orders.cheque_settlement_undone.v1: the bounce is unpaid again,
// so the follow-up its state calls for opens again. Idempotent as [ChequeSubscriber.HandleBounced] and
// [ChequeSubscriber.HandleNoticeSent], which it hands the facts to.
func (h *ChequeSubscriber) HandleSettlementUndone(ctx context.Context, evt *ordersevents.ChequeSettlementUndoneV1) error {
	switch {
	case evt.ComplaintFiled:
		return nil
	case evt.NoticeSentOn == nil:
		return h.HandleBounced(ctx, &ordersevents.ChequeBouncedV1{
			ChequeID: evt.ChequeID, TenantIDClaim: evt.TenantIDClaim, CustomerLeadID: evt.CustomerLeadID, Presentation: evt.Presentation,
			Reason: evt.Reason, S138Eligible: evt.S138Eligible, MemoReceivedOn: evt.MemoReceivedOn, RecordedByMembershipID: evt.RecordedByMembershipID,
		})
	default:
		return h.HandleNoticeSent(ctx, &ordersevents.ChequeNoticeSentV1{
			ChequeID: evt.ChequeID, TenantIDClaim: evt.TenantIDClaim, CustomerLeadID: evt.CustomerLeadID, Presentation: evt.Presentation,
			SentOn: *evt.NoticeSentOn, ServedOn: evt.NoticeServedOn, RecordedByMembershipID: evt.RecordedByMembershipID,
		})
	}
}

// ChequeHandlers registers the cheque subscribers.
func ChequeHandlers(s *ChequeSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerChequeBounced, s.HandleBounced),
		cqrs.NewEventHandler(HandlerChequeNoticeSent, s.HandleNoticeSent),
		cqrs.NewEventHandler(HandlerChequeSettled, s.HandleSettled),
		cqrs.NewEventHandler(HandlerChequeComplaintFiled, s.HandleComplaintFiled),
		cqrs.NewEventHandler(HandlerChequeRepresented, s.HandleRepresented),
		cqrs.NewEventHandler(HandlerChequeSettlementUndone, s.HandleSettlementUndone),
	}
}
