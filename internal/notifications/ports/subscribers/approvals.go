package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/money"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// arch-test:idempotency-via-dedup-window — both handlers route through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, source request, category) suppresses a
// re-delivered event (ErrDuplicateInDedupWindow → success); the router IdempotencyMiddleware is the
// primary dedup.

// Handler names for the approvals notices — CI-stable. DO NOT rename.
const (
	HandlerApprovalRequested = "notifications.subscribers.ApprovalRequested"
	HandlerApprovalDecided   = "notifications.subscribers.ApprovalDecided"
)

// ApprovalSubscriber tells people about discount and write-off approval requests (approvals design
// 2026-11-29): a new request goes to ONE person, the nearest member above the requester who may
// decide it; a decision goes back to the requester. One notice each.
type ApprovalSubscriber struct {
	create    command.CreateNotificationHandler
	approvers command.ApproverResolver
	log       *slog.Logger
}

// NewApprovalSubscriber wires the subscriber. approvers and log are required.
func NewApprovalSubscriber(create command.CreateNotificationHandler, approvers command.ApproverResolver, log *slog.Logger) *ApprovalSubscriber {
	if approvers == nil || log == nil {
		panic("subscribers: NewApprovalSubscriber approvers and log required")
	}
	return &ApprovalSubscriber{create: create, approvers: approvers, log: log}
}

// ApprovalHandlers registers the two approvals notices. Replay-safe: a request raised and a decision
// taken stay true, and the dedup window keeps a double delivery to one row.
func ApprovalHandlers(s *ApprovalSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerApprovalRequested, s.HandleRequested)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerApprovalDecided, s.HandleDecided)),
	}
}

// HandleRequested is the typed cqrs handler for orders.approval_requested.v1: the nearest member
// who may decide the request is told it waits for them. A request nobody may decide (no chain, no
// administrator with the permission and the limit) is logged and acknowledged: retrying cannot
// make an approver appear.
func (h *ApprovalSubscriber) HandleRequested(ctx context.Context, evt *ordersevents.ApprovalRequestedV1) error {
	tid := tenant.ID(evt.TenantIDClaim.String())
	to, err := h.approvers.NearestApprover(ctx, command.ApprovalAsk{
		TenantID: tid, Kind: evt.Kind, Requester: membership.ID(evt.Requester),
		RequesterRank: evt.RequesterRank, Value: evt.RequestedValue,
	})
	if err != nil {
		return fmt.Errorf("notifications approval-requested: approver: %w", err)
	}
	if to == "" {
		h.log.WarnContext(ctx, "notifications: an approval request has nobody who may decide it",
			"tenant_id", evt.TenantIDClaim.String(), "request_id", evt.RequestID, "kind", evt.Kind)
		return nil
	}
	what := approvalWhat(evt.Kind, evt.RequestedValue)
	_, err = h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID: tid, RecipientMembershipID: to,
		Category: notification.CategoryApprovalRequested,
		Title:    fmt.Sprintf("Approval needed: %s on %s", what, evt.Ref),
		Body: fmt.Sprintf("Above the requester's own limit of %s. Open it to approve or reject.",
			approvalAmount(evt.Kind, evt.LimitAtRequest)),
		SourceModule: "orders", SourceEntityType: SourceApprovalRequest, SourceEntityID: evt.RequestID,
		DeepLink:              approvalLink("queue", evt.Kind, evt.RequestID),
		CreatedByMembershipID: membership.ID(evt.Requester),
	})
	if err != nil {
		return fmt.Errorf("notifications approval-requested: %w", err)
	}
	return nil
}

// HandleDecided is the typed cqrs handler for orders.approval_decided.v1: the requester is told
// their request was approved or rejected (with the reason). A withdrawn or superseded request is
// the requester's own doing (they took it back, or revised the quote), so nobody is told.
func (h *ApprovalSubscriber) HandleDecided(ctx context.Context, evt *ordersevents.ApprovalDecidedV1) error {
	var title, body string
	what := approvalWhat(evt.Kind, evt.RequestedValue)
	switch evt.State {
	case "approved":
		title = fmt.Sprintf("Approved: %s on %s", what, evt.Ref)
		if evt.Kind == "write_off" {
			body = "The write-off has posted against the invoice."
		} else {
			body = "You can make the order from the quotation now."
		}
	case "rejected":
		title = fmt.Sprintf("Rejected: %s on %s", what, evt.Ref)
		body = "Reason: " + evt.DecisionReason
	default:
		return nil
	}
	if evt.Requester == "" || evt.DecidedBy == evt.Requester {
		return nil
	}
	_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), RecipientMembershipID: membership.ID(evt.Requester),
		Category: notification.CategoryApprovalDecided, Title: title, Body: body,
		SourceModule: "orders", SourceEntityType: SourceApprovalRequest, SourceEntityID: evt.RequestID,
		DeepLink:              approvalLink("mine", evt.Kind, evt.RequestID),
		CreatedByMembershipID: membership.ID(evt.DecidedBy),
	})
	if err != nil {
		return fmt.Errorf("notifications approval-decided: %w", err)
	}
	return nil
}

// approvalLink is the request in the web Approvals app: /approvals/{queue|mine}/{discounts|write-offs}/{id}.
func approvalLink(box, kind, id string) string {
	section := "discounts"
	if kind == "write_off" {
		section = "write-offs"
	}
	return "/approvals/" + box + "/" + section + "/" + id
}

// approvalWhat names a request: "8% discount", "₹450 write-off".
func approvalWhat(kind string, value int64) string {
	if kind == "write_off" {
		return approvalAmount(kind, value) + " write-off"
	}
	return approvalAmount(kind, value) + " discount"
}

// approvalAmount reads a value: basis points as a percent (850 → "8.5%"), paise as rupees in the
// Indian grouping of money.FormatPaiseINR, whole rupees without the paise (12500000 → "₹1,25,000",
// 4550 → "₹45.50").
func approvalAmount(kind string, value int64) string {
	if kind == "write_off" {
		return strings.TrimSuffix(money.FormatPaiseINR(value), ".00")
	}
	pct := strconv.FormatInt(value/100, 10)
	if frac := value % 100; frac != 0 {
		pct += "." + strings.TrimRight(fmt.Sprintf("%02d", frac), "0")
	}
	return pct + "%"
}
