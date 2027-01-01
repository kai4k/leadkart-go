package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerDrugLicenceExpiring is CI-stable. DO NOT rename.
const HandlerDrugLicenceExpiring = "notifications.subscribers.DrugLicenceExpiring"

// DrugLicenceExpirySubscriber tells the company's administrators their drug licence is lapsing.
//
// Idempotent by unique index: one notice per recipient, licence, end date and stage.
type DrugLicenceExpirySubscriber struct {
	create     command.CreateNotificationHandler
	recipients command.CompanyAdminResolver
	log        *slog.Logger
}

// NewDrugLicenceExpirySubscriber wires the subscriber. recipients and log are required.
func NewDrugLicenceExpirySubscriber(create command.CreateNotificationHandler, recipients command.CompanyAdminResolver, log *slog.Logger) *DrugLicenceExpirySubscriber {
	if recipients == nil || log == nil {
		panic("subscribers: NewDrugLicenceExpirySubscriber recipients and log required")
	}
	return &DrugLicenceExpirySubscriber{create: create, recipients: recipients, log: log}
}

// HandleDrugLicenceExpiring is the typed cqrs handler for identity.drug_licence_expiring.v1. The
// daily scan raises it again every day; the source id makes each stage one notice.
func (h *DrugLicenceExpirySubscriber) HandleDrugLicenceExpiring(ctx context.Context, evt *identityevents.DrugLicenceExpiringV1) error {
	tid := tenancy.ID(evt.TenantIDClaim.String())
	people, err := h.recipients.CompanyAdmins(ctx, tid)
	if err != nil {
		return fmt.Errorf("notifications licence expiry: recipients: %w", err)
	}
	if len(people) == 0 {
		h.log.WarnContext(ctx, "notifications: a licence expiry has no recipient", "tenant_id", tid.String())
		return nil
	}
	stage, verb := "soon", "expires on"
	if evt.Expired {
		stage, verb = "expired", "expired on"
	}
	for _, m := range people {
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID: tid, RecipientMembershipID: m, Category: notification.CategoryLicenceExpiry,
			Title:        fmt.Sprintf("Drug licence %s %s %s", evt.Number, verb, evt.ValidTo.UTC().Format(alertDateLayout)),
			Body:         "Renew it and record the new validity under the company's licences.",
			SourceModule: "identity", SourceEntityType: SourceDrugLicenceExpiry,
			SourceEntityID: fmt.Sprintf("%s:%s:%s", evt.LicenceID, stage, evt.ValidTo.UTC().Format(time.DateOnly)),
			DeepLink:       "/settings/tenant/licences",
		}); err != nil {
			return fmt.Errorf("notifications licence expiry: %w", err)
		}
	}
	return nil
}

// DrugLicenceExpiryHandlers registers the licence notice. Not replay-safe: "expires" is a claim about
// the day, and the daily scan raises it again.
func DrugLicenceExpiryHandlers(s *DrugLicenceExpirySubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{cqrs.NewEventHandler(HandlerDrugLicenceExpiring, s.HandleDrugLicenceExpiring)}
}
