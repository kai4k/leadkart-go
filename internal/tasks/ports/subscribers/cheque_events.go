package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
)

// Handler names for the cheque subscribers — CI-stable. DO NOT rename.
const (
	HandlerChequeBounced    = "tasks.subscribers.ChequeBounced"
	HandlerChequeNoticeSent = "tasks.subscribers.ChequeNoticeSent"
)

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down:
// command.AutoCreateChequeFollowUpHandler.Handle hits the partial-unique-index uq_tasks_source_open
// on (entity type, cheque id) and short-circuits with AlreadyExisted=true on replay.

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
	log          *slog.Logger
}

// NewChequeSubscriber wires the subscriber.
func NewChequeSubscriber(create command.AutoCreateChequeFollowUpHandler, autoComplete command.AutoCompleteBySourceHandler, log *slog.Logger) *ChequeSubscriber {
	if log == nil {
		panic("subscribers: NewChequeSubscriber log required")
	}
	return &ChequeSubscriber{create: create, autoComplete: autoComplete, log: log}
}

// HandleBounced is the typed cqrs handler for orders.cheque_bounced.v1. Only a Section 138 eligible
// return needs a demand notice; a technical return (re-present it) needs no task.
func (h *ChequeSubscriber) HandleBounced(ctx context.Context, evt *ordersevents.ChequeBouncedV1) error {
	if !evt.S138Eligible || evt.RecordedByMembershipID == "" {
		return nil
	}
	due := evt.MemoReceivedOn.UTC().AddDate(0, 0, demandNoticeWindowDays)
	out, err := h.create.Handle(ctx, command.AutoCreateChequeFollowUpCommand{
		TenantID: tenant.ID(evt.TenantID), SourceEntityType: sourceDemandNotice, ChequeID: evt.ChequeID, LeadID: evt.CustomerLeadID,
		AssignedTo:  evt.RecordedByMembershipID,
		Title:       "Send the demand notice for a bounced cheque by " + due.Format(dateLayout),
		Description: "The bank returned the cheque (" + evt.Reason + "). Section 138: the demand notice must go out within 30 days of the return memo.",
		DueAt:       due,
	})
	if err != nil {
		return fmt.Errorf("tasks subscribers: cheque bounced: %w", err)
	}
	if out.AlreadyExisted {
		h.log.InfoContext(ctx, "tasks: cheque demand-notice task duplicate (idempotency hit)", "cheque_id", evt.ChequeID)
	}
	return nil
}

// HandleNoticeSent is the typed cqrs handler for orders.cheque_notice_sent.v1: the demand-notice task
// is done, and a served notice opens the 15-day payment window.
func (h *ChequeSubscriber) HandleNoticeSent(ctx context.Context, evt *ordersevents.ChequeNoticeSentV1) error {
	if evt.RecordedByMembershipID == "" {
		return nil
	}
	tid := tenant.ID(evt.TenantID)
	if _, err := h.autoComplete.Handle(ctx, command.AutoCompleteBySourceCommand{
		TenantID: tid, SourceEntityType: sourceDemandNotice, SourceEntityID: evt.ChequeID, ActorID: evt.RecordedByMembershipID,
	}); err != nil {
		return fmt.Errorf("tasks subscribers: cheque notice: complete the notice task: %w", err)
	}
	if evt.ServedOn == nil {
		return nil // no service date yet: no deadline to follow
	}
	paymentDue := evt.ServedOn.UTC().AddDate(0, 0, paymentWindowDays)
	if _, err := h.create.Handle(ctx, command.AutoCreateChequeFollowUpCommand{
		TenantID: tid, SourceEntityType: sourcePaymentWindow, ChequeID: evt.ChequeID, LeadID: evt.CustomerLeadID,
		AssignedTo:  evt.RecordedByMembershipID,
		Title:       "Cheque payment due by " + paymentDue.Format(dateLayout) + "; the complaint window opens " + paymentDue.AddDate(0, 0, 1).Format(dateLayout),
		Description: "The demand notice was served on " + evt.ServedOn.UTC().Format(dateLayout) + ". If the drawer has not paid within 15 days, a complaint can be filed within one month after that.",
		DueAt:       paymentDue,
	}); err != nil {
		return fmt.Errorf("tasks subscribers: cheque notice: %w", err)
	}
	return nil
}

// ChequeHandlers registers the two cheque subscribers.
func ChequeHandlers(s *ChequeSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerChequeBounced, s.HandleBounced),
		cqrs.NewEventHandler(HandlerChequeNoticeSent, s.HandleNoticeSent),
	}
}
