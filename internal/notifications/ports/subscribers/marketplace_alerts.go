package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// arch-test:idempotency-via-dedup-window — every notification routes through CreateNotification → repository.Add, whose
// time-windowed dedup probe suppresses a re-delivered alert (ErrDuplicateInDedupWindow → success); each alert's source id names the
// line it crossed, so the purchase that crossed it is the only one that says it.

// HandlerMarketplaceAllowanceAlert is the CI-stable handler name of the lead allowance alerts. DO NOT rename.
const HandlerMarketplaceAllowanceAlert = "notifications.subscribers.MarketplaceAllowanceAlert"

// SourceMarketplaceAllowance is the source type of the allowance alerts; the notice opens the marketplace.
const SourceMarketplaceAllowance = "marketplace_allowance"

// lowAllowanceDivisor: the allowance is low at a fifth of its total, rounded up.
const lowAllowanceDivisor = 5

// MarketplaceAlertSubscriber tells a company's buyers when its free lead allowance runs low, runs out, or the day's cap is reached
// (`platform.lead_purchase_charged.v1`), one notice each per recipient.
type MarketplaceAlertSubscriber struct {
	create     command.CreateNotificationHandler
	recipients command.MarketplaceAlertRecipientResolver
	log        *slog.Logger
}

// NewMarketplaceAlertSubscriber wires the subscriber. recipients and log are required.
func NewMarketplaceAlertSubscriber(create command.CreateNotificationHandler, recipients command.MarketplaceAlertRecipientResolver, log *slog.Logger) *MarketplaceAlertSubscriber {
	if recipients == nil || log == nil {
		panic("subscribers: NewMarketplaceAlertSubscriber recipients and log required")
	}
	return &MarketplaceAlertSubscriber{create: create, recipients: recipients, log: log}
}

// Handle is the typed cqrs handler for platform.lead_purchase_charged.v1.
func (h *MarketplaceAlertSubscriber) Handle(ctx context.Context, evt *platformevents.LeadPurchaseChargedV1) error {
	var notices []command.CreateNotificationCommand
	day := evt.OccurredAtUTC.UTC().Format(time.DateOnly)
	if total, left := evt.AllowanceTotal, evt.AllowanceLeft; total != nil && left != nil {
		switch {
		case *left == 0:
			notices = append(notices, command.CreateNotificationCommand{
				Title: "Your free lead allowance is used up", Body: fmt.Sprintf("All %d free leads are taken.", *total),
				SourceEntityID: fmt.Sprintf("%s:used_up", evt.TenantIDClaim),
			})
		case *left == lowAllowanceThreshold(*total):
			notices = append(notices, command.CreateNotificationCommand{
				Title: "Your free lead allowance is running low", Body: fmt.Sprintf("%d of %d free leads are left.", *left, *total),
				SourceEntityID: fmt.Sprintf("%s:low:%d", evt.TenantIDClaim, *left),
			})
		}
	}
	if evt.DailyCapReached {
		notices = append(notices, command.CreateNotificationCommand{
			Title: "You have reached today's lead limit", Body: "More leads can be bought from tomorrow.",
			SourceEntityID: fmt.Sprintf("%s:daily_cap:%s", evt.TenantIDClaim, day),
		})
	}
	if len(notices) == 0 {
		return nil
	}
	tid := tenant.ID(evt.TenantIDClaim.String())
	people, err := h.recipients.MarketplaceAlertRecipients(ctx, tid)
	if err != nil {
		return fmt.Errorf("notifications marketplace alert: recipients: %w", err)
	}
	if len(people) == 0 {
		h.log.WarnContext(ctx, "notifications: a lead allowance alert has no recipient", "tenant_id", tid.String())
		return nil
	}
	for _, tpl := range notices {
		tpl.Category, tpl.SourceModule, tpl.SourceEntityType, tpl.DeepLink = notification.CategoryMarketplaceAllowance, "platform", SourceMarketplaceAllowance, "/marketplace"
		for _, m := range people {
			cmd := tpl
			cmd.TenantID, cmd.RecipientMembershipID = tid, m
			if _, err := h.create.Handle(ctx, cmd); err != nil {
				return fmt.Errorf("notifications marketplace alert: %w", err)
			}
		}
	}
	return nil
}

// lowAllowanceThreshold is the number of free leads left at which the buyers are warned: a fifth of the total, rounded up.
func lowAllowanceThreshold(total int) int {
	return (total + lowAllowanceDivisor - 1) / lowAllowanceDivisor
}

// MarketplaceAlertHandlers registers the allowance alert. Not replay-safe: "running low" is a claim about the moment the
// purchase was charged.
func MarketplaceAlertHandlers(s *MarketplaceAlertSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{cqrs.NewEventHandler(HandlerMarketplaceAllowanceAlert, s.Handle)}
}
