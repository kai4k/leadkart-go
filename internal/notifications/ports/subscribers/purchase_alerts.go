package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// arch-test:idempotency-via-dedup-window — every notification routes through
// CreateNotification → repository.Add, whose time-windowed dedup probe suppresses a
// re-delivered alert (ErrDuplicateInDedupWindow → success); the purchase scan's own
// ledger raises each alert at most once a business day.

// Handler names for the purchase alerts — CI-stable. DO NOT rename.
const (
	HandlerPurchaseOrderOverdue     = "notifications.subscribers.PurchaseOrderOverdue"
	HandlerPurchaseBillDue          = "notifications.subscribers.PurchaseBillDue"
	HandlerPurchaseJobWorkReturnDue = "notifications.subscribers.PurchaseJobWorkReturnDue"
)

// PurchaseAlertSubscriber turns the daily purchase alerts into inbox notifications, one per recipient.
type PurchaseAlertSubscriber struct {
	create     command.CreateNotificationHandler
	recipients command.PurchaseAlertRecipientResolver
	log        *slog.Logger
}

// NewPurchaseAlertSubscriber wires the subscriber. recipients and log are required.
func NewPurchaseAlertSubscriber(create command.CreateNotificationHandler, recipients command.PurchaseAlertRecipientResolver, log *slog.Logger) *PurchaseAlertSubscriber {
	if recipients == nil || log == nil {
		panic("subscribers: NewPurchaseAlertSubscriber recipients and log required")
	}
	return &PurchaseAlertSubscriber{create: create, recipients: recipients, log: log}
}

func (h *PurchaseAlertSubscriber) notify(ctx context.Context, tid tenant.ID, people []membership.ID, tpl command.CreateNotificationCommand) error {
	if len(people) == 0 {
		h.log.WarnContext(ctx, "notifications: a purchase alert has no recipient", "tenant_id", tid.String(), "entity", tpl.SourceEntityID)
		return nil
	}
	for _, m := range people {
		cmd := tpl
		cmd.TenantID, cmd.RecipientMembershipID = tid, m
		if _, err := h.create.Handle(ctx, cmd); err != nil {
			return fmt.Errorf("notifications purchase alert: %w", err)
		}
	}
	return nil
}

// HandleOrderOverdue is the typed cqrs handler for purchase.order_overdue.v1.
func (h *PurchaseAlertSubscriber) HandleOrderOverdue(ctx context.Context, evt *purchaseevents.OrderOverdueV1) error {
	tid := tenant.ID(evt.TenantIDClaim.String())
	people, err := h.recipients.OrderAlertRecipients(ctx, tid)
	if err != nil {
		return fmt.Errorf("notifications purchase alert: recipients: %w", err)
	}
	return h.notify(ctx, tid, people, command.CreateNotificationCommand{
		Category:     notification.CategoryPurchaseOrderOverdue,
		Title:        fmt.Sprintf("%s (%s) is %d days late", evt.Number, evt.SupplierName, evt.DaysLate),
		Body:         fmt.Sprintf("The goods were expected on %s.", evt.ExpectedOn.UTC().Format(alertDateLayout)),
		SourceModule: "purchase", SourceEntityType: SourcePurchaseOrderOverdue,
		SourceEntityID: fmt.Sprintf("%s:%s", evt.OrderID, evt.OccurredAtUTC.UTC().Format(time.DateOnly)),
		DeepLink:       "/purchase/orders/" + evt.OrderID.String(),
	})
}

// HandleBillDue is the typed cqrs handler for purchase.bill_due.v1.
func (h *PurchaseAlertSubscriber) HandleBillDue(ctx context.Context, evt *purchaseevents.BillDueV1) error {
	tid := tenant.ID(evt.TenantIDClaim.String())
	people, err := h.recipients.PaymentAlertRecipients(ctx, tid)
	if err != nil {
		return fmt.Errorf("notifications purchase alert: recipients: %w", err)
	}
	// a purchase bill opens as itself; an opening payable from the old books (preflight M4) opens as itself,
	// at /purchase/payables/opening/{id}, beside the payables list
	label := fmt.Sprintf("%s (%s, %s)", evt.Number, evt.SupplierName, evt.InvoiceNo)
	source, entity, link := SourcePurchaseBillDue, evt.BillID, "/purchase/bills/"+evt.BillID.String()
	if evt.OpeningPayableID != uuid.Nil {
		switch {
		case evt.InvoiceNo != "":
			label = fmt.Sprintf("Opening bill %s (%s)", evt.InvoiceNo, evt.SupplierName)
		case evt.OpeningKind == "bill": // a bill imported without its number (lane OA round 1), never the balance
			label = fmt.Sprintf("Opening bill of %s (no number, %s)", evt.BillDate.UTC().Format(alertDateLayout), evt.SupplierName)
		default:
			label = "The opening balance of " + evt.SupplierName
		}
		source, entity, link = SourcePurchaseOpeningPayableDue, evt.OpeningPayableID, "/purchase/payables/opening/"+evt.OpeningPayableID.String()
	}
	title := fmt.Sprintf("%s is due on %s", label, evt.DueOn.UTC().Format(alertDateLayout))
	if evt.DaysPastDue > 0 {
		title = fmt.Sprintf("%s is %d days overdue", label, evt.DaysPastDue)
	}
	body := fmt.Sprintf("Rs %d.%02d is still owed.", evt.OutstandingPaise/100, evt.OutstandingPaise%100)
	if a := evt.SupplierOnAccountPaise; a > 0 { // the supplier balance's on_account_paise: credit not yet applied (lane OA, N-1)
		body += fmt.Sprintf(" Rs %d.%02d credit with this supplier (advances, on-account payments, debit notes) is not yet applied.", a/100, a%100)
	}
	return h.notify(ctx, tid, people, command.CreateNotificationCommand{
		Category: notification.CategoryPurchaseBillDue, Title: title,
		Body:         body,
		SourceModule: "purchase", SourceEntityType: source,
		SourceEntityID: fmt.Sprintf("%s:%s", entity, evt.OccurredAtUTC.UTC().Format(time.DateOnly)),
		DeepLink:       link,
	})
}

// HandleJobWorkReturnDue is the typed cqrs handler for purchase.job_work_return_due.v1.
func (h *PurchaseAlertSubscriber) HandleJobWorkReturnDue(ctx context.Context, evt *purchaseevents.JobWorkReturnDueV1) error {
	tid := tenant.ID(evt.TenantIDClaim.String())
	people, err := h.recipients.JobWorkAlertRecipients(ctx, tid)
	if err != nil {
		return fmt.Errorf("notifications purchase alert: recipients: %w", err)
	}
	on := evt.ReturnDueOn.UTC().Format(alertDateLayout)
	title, body := "Job work due back: "+evt.Number, fmt.Sprintf("The material sent to %s is due back on %s.", evt.JobWorkerName, on)
	if evt.Overdue {
		title, body = "Job work overdue: "+evt.Number, fmt.Sprintf("The material sent to %s was due back on %s.", evt.JobWorkerName, on)
	}
	return h.notify(ctx, tid, people, command.CreateNotificationCommand{
		Category: notification.CategoryPurchaseJobWorkReturnDue, Title: title, Body: body,
		SourceModule: "purchase", SourceEntityType: SourcePurchaseJobWorkReturnDue,
		SourceEntityID: fmt.Sprintf("%s:%s", evt.ChallanID, evt.OccurredAtUTC.UTC().Format(time.DateOnly)),
		DeepLink:       "/purchase/job-work/" + evt.ChallanID.String(),
	})
}

// PurchaseAlertHandlers registers the three purchase alerts. Not replay-safe: "late" and "due" are claims
// about the day. The daily scan raises late orders and due bills again, job-work returns once per stage.
func PurchaseAlertHandlers(s *PurchaseAlertSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerPurchaseOrderOverdue, s.HandleOrderOverdue),
		cqrs.NewEventHandler(HandlerPurchaseBillDue, s.HandleBillDue),
		cqrs.NewEventHandler(HandlerPurchaseJobWorkReturnDue, s.HandleJobWorkReturnDue),
	}
}
