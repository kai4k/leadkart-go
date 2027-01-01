package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// Idempotent by dedup-window: every notification routes through
// CreateNotification → repository.Add, whose time-windowed dedup probe suppresses a
// re-delivered alert (ErrDuplicateInDedupWindow → success); the router
// IdempotencyMiddleware is the primary dedup.

// Handler names for the receivable alerts — CI-stable. DO NOT rename.
const (
	HandlerInvoiceDueSoon  = "notifications.subscribers.InvoiceDueSoon"
	HandlerInvoiceOverdue  = "notifications.subscribers.InvoiceOverdue"
	HandlerChequeBounced   = "notifications.subscribers.ChequeBounced"
	HandlerPaymentReceived = "notifications.subscribers.PaymentReceived"
)

// ReceivableAlertSubscriber turns the Orders receivable alerts and a bounced cheque into inbox
// notifications: an invoice due soon or overdue goes to accounts and to the customer's lead owner, a
// bounced cheque to the rep who owns the customer (design invoice-due-dates-design.md Q4 pick (a),
// cheque-deposits-design.md section 4).
type ReceivableAlertSubscriber struct {
	create     command.CreateNotificationHandler
	recipients command.ReceivableAlertRecipientResolver
	log        *slog.Logger
}

// NewReceivableAlertSubscriber wires the subscriber. recipients and log are required.
func NewReceivableAlertSubscriber(create command.CreateNotificationHandler, recipients command.ReceivableAlertRecipientResolver, log *slog.Logger) *ReceivableAlertSubscriber {
	if recipients == nil || log == nil {
		panic("subscribers: NewReceivableAlertSubscriber recipients and log required")
	}
	return &ReceivableAlertSubscriber{create: create, recipients: recipients, log: log}
}

// people is the distinct recipients: accounts (when wanted) plus the lead owner.
func (h *ReceivableAlertSubscriber) people(ctx context.Context, tid tenancy.ID, leadID string, withAccounts bool) ([]memberid.ID, error) {
	var out []memberid.ID
	if withAccounts {
		accounts, err := h.recipients.AccountsRecipients(ctx, tid)
		if err != nil {
			return nil, fmt.Errorf("accounts recipients: %w", err)
		}
		out = append(out, accounts...)
	}
	owner, ok, err := h.recipients.LeadOwner(ctx, tid, leadID)
	if err != nil {
		return nil, fmt.Errorf("lead owner: %w", err)
	}
	if ok && !slices.Contains(out, owner) {
		out = append(out, owner)
	}
	return out, nil
}

// notify creates one notification per recipient. A company with no one to tell is logged and
// acknowledged: retrying cannot make a recipient appear.
func (h *ReceivableAlertSubscriber) notify(ctx context.Context, tid tenancy.ID, leadID string, withAccounts bool, tpl command.CreateNotificationCommand) error {
	people, err := h.people(ctx, tid, leadID, withAccounts)
	if err != nil {
		return fmt.Errorf("notifications receivable alert: %w", err)
	}
	if len(people) == 0 {
		h.log.WarnContext(ctx, "notifications: a receivable alert has no recipient", "tenant_id", tid.String(), "entity", tpl.SourceEntityID)
		return nil
	}
	for _, m := range people {
		cmd := tpl
		cmd.TenantID, cmd.RecipientMembershipID = tid, m
		if _, err := h.create.Handle(ctx, cmd); err != nil {
			return fmt.Errorf("notifications receivable alert: %w", err)
		}
	}
	return nil
}

func rupees(paise int64) string { return fmt.Sprintf("Rs %d.%02d", paise/100, paise%100) }

// dueRecord is what a due alert is about: an invoice, or an opening receivable from the old books
// (preflight M4), which opens as itself (its own source types, the opening_receivable target).
type dueRecord struct {
	label, id, link, dueSoon, overdue string
}

// An opening is named by its old number; a bill imported without one by its date (lane OA round 1: it is a
// bill, never the opening balance); the ledger difference is the opening balance.
func dueRecordOf(invoiceID, openingID, number, openingKind string, billDate time.Time) dueRecord {
	if openingID == "" {
		return dueRecord{label: "Invoice " + number, id: invoiceID, link: "/payments/due/" + invoiceID,
			dueSoon: SourceInvoiceDueSoon, overdue: SourceInvoiceOverdue}
	}
	label := "Opening balance"
	switch {
	case number != "":
		label = "Opening bill " + number
	case openingKind == "bill":
		label = "Opening bill of " + billDate.UTC().Format(alertDateLayout) + " (no number)"
	}
	return dueRecord{label: label, id: openingID, link: "/payments/due/opening/" + openingID,
		dueSoon: SourceOpeningReceivableDueSoon, overdue: SourceOpeningReceivableOverdue}
}

// HandleDueSoon is the typed cqrs handler for orders.invoice_due_soon.v1.
func (h *ReceivableAlertSubscriber) HandleDueSoon(ctx context.Context, evt *ordersevents.InvoiceDueSoonV1) error {
	rec := dueRecordOf(evt.InvoiceID, evt.OpeningReceivableID, evt.InvoiceNumber, evt.OpeningKind, evt.BillDate)
	title := fmt.Sprintf("%s is due in %d days", rec.label, evt.DaysToDue)
	if evt.DaysToDue == 0 {
		title = rec.label + " is due today"
	}
	return h.notify(ctx, tenancy.ID(evt.TenantIDClaim.String()), evt.CustomerLeadID, true, command.CreateNotificationCommand{
		Category: notification.CategoryInvoiceDueSoon, Title: title,
		Body:         fmt.Sprintf("%s is outstanding, due %s.", rupees(evt.OutstandingPaise), evt.DueOn.UTC().Format(alertDateLayout)),
		SourceModule: "orders", SourceEntityType: rec.dueSoon,
		SourceEntityID: fmt.Sprintf("%s:%s", rec.id, evt.ScannedAtUTC.UTC().Format("2006-01-02")),
		DeepLink:       rec.link,
	})
}

// HandleOverdue is the typed cqrs handler for orders.invoice_overdue.v1.
func (h *ReceivableAlertSubscriber) HandleOverdue(ctx context.Context, evt *ordersevents.InvoiceOverdueV1) error {
	rec := dueRecordOf(evt.InvoiceID, evt.OpeningReceivableID, evt.InvoiceNumber, evt.OpeningKind, evt.BillDate)
	return h.notify(ctx, tenancy.ID(evt.TenantIDClaim.String()), evt.CustomerLeadID, true, command.CreateNotificationCommand{
		Category:     notification.CategoryInvoiceOverdue,
		Title:        fmt.Sprintf("%s is %d days overdue", rec.label, evt.DaysPastDue),
		Body:         fmt.Sprintf("%s is outstanding, was due %s.", rupees(evt.OutstandingPaise), evt.DueOn.UTC().Format(alertDateLayout)),
		SourceModule: "orders", SourceEntityType: rec.overdue,
		SourceEntityID: fmt.Sprintf("%s:%s", rec.id, evt.ScannedAtUTC.UTC().Format("2006-01-02")),
		DeepLink:       rec.link,
	})
}

// HandleChequeBounced is the typed cqrs handler for orders.cheque_bounced.v1: the rep who owns the customer.
func (h *ReceivableAlertSubscriber) HandleChequeBounced(ctx context.Context, evt *ordersevents.ChequeBouncedV1) error {
	return h.notify(ctx, tenancy.ID(evt.TenantIDClaim.String()), evt.CustomerLeadID, false, command.CreateNotificationCommand{
		Category:     notification.CategoryChequeBounced,
		Title:        fmt.Sprintf("A cheque of %s bounced", rupees(evt.AmountPaise)),
		Body:         "The bank returned a customer's cheque (" + evt.Reason + "). Follow up with the customer.",
		SourceModule: "orders", SourceEntityType: SourceChequeBounced, SourceEntityID: evt.ChequeID,
		DeepLink: "/payments/bounced/" + evt.ChequeID,
	})
}

// HandleReceiptRecorded is the typed cqrs handler for orders.receipt_recorded.v2: accounts and the
// customer's owner, never the one who recorded it. A cancelled order's money kept as an advance is no
// new payment.
func (h *ReceivableAlertSubscriber) HandleReceiptRecorded(ctx context.Context, evt *ordersevents.ReceiptRecordedV2) error {
	if evt.FromOrderID != "" {
		return nil
	}
	tid := tenancy.ID(evt.TenantIDClaim.String())
	people, err := h.people(ctx, tid, evt.CustomerLeadID, true)
	if err != nil {
		return fmt.Errorf("notifications payment received: %w", err)
	}
	for _, m := range people {
		if m.String() == evt.RecordedByMembershipID {
			continue
		}
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID: tid, RecipientMembershipID: m, Category: notification.CategoryPaymentReceived,
			Title:        fmt.Sprintf("Payment of %s received", rupees(evt.AmountPaise)),
			Body:         "Receipt " + evt.Number + " was recorded.",
			SourceModule: "orders", SourceEntityType: SourceReceipt, SourceEntityID: evt.ReceiptID,
			DeepLink: "/payments/receipts/" + evt.ReceiptID,
		}); err != nil {
			return fmt.Errorf("notifications payment received: %w", err)
		}
	}
	return nil
}

// ReceivableAlertHandlers registers the receivable alerts and the payment notice. The due-soon and overdue alerts are
// claims about now (a late one for an invoice paid since would say something false; the daily scan
// raises it again), so they are not replay-safe; a bounced cheque is a fact that does not un-happen.
func ReceivableAlertHandlers(s *ReceivableAlertSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerInvoiceDueSoon, s.HandleDueSoon),
		cqrs.NewEventHandler(HandlerInvoiceOverdue, s.HandleOverdue),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerChequeBounced, s.HandleChequeBounced)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPaymentReceived, s.HandleReceiptRecorded)),
	}
}
