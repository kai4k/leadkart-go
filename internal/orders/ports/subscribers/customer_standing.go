package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"

	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
)

// The CI-stable handler names. DO NOT rename.
const (
	HandlerCustomerCloseRequested  = "orders.subscribers.CustomerCloseRequested"
	HandlerCustomerReopened        = "orders.subscribers.CustomerReopened"
	HandlerCustomerLicencesChanged = "orders.subscribers.CustomerLicencesChanged"
)

// arch-test:idempotency-via-noop-on-replay — a close rewrites the same state and CRM ignores a repeated answer; a
// reopen only opens a customer closed before the conversion; licences are stored only when newer.

// CustomerStandingSubscriber applies CRM's facts about a customer (undo of a conversion, conversion, licences).
type CustomerStandingSubscriber struct {
	h command.CustomerStanding
}

// NewCustomerStandingSubscriber wires the subscriber.
func NewCustomerStandingSubscriber(h command.CustomerStanding) *CustomerStandingSubscriber {
	return &CustomerStandingSubscriber{h: h}
}

// HandleCloseRequested answers crm.lead_conversion_undo_requested.v1.
func (s *CustomerStandingSubscriber) HandleCloseRequested(ctx context.Context, e *crmevents.CrmLeadConversionUndoRequestedV1) error {
	tid, err := envelopeTenant(ctx, e.TenantIDClaim)
	if err != nil {
		return err
	}
	return s.h.Close(ctx, tid, e.TenantIDClaim, e.LeadID, e.RequestedByMembershipID)
}

// HandleConverted reopens a customer converted again.
func (s *CustomerStandingSubscriber) HandleConverted(ctx context.Context, e *crmevents.CrmLeadConvertedV1) error {
	tid, err := envelopeTenant(ctx, e.TenantIDClaim)
	if err != nil {
		return err
	}
	return s.h.Reopen(ctx, tid, e.LeadID.String(), e.OccurredAtUTC)
}

// HandleLicencesChanged replaces the replicated licences.
func (s *CustomerStandingSubscriber) HandleLicencesChanged(ctx context.Context, e *crmevents.CrmLeadLicencesChangedV1) error {
	tid, err := envelopeTenant(ctx, e.TenantIDClaim)
	if err != nil {
		return err
	}
	ls := make([]customerlicence.Licence, len(e.Licences))
	for i, l := range e.Licences {
		ls[i] = customerlicence.Licence{Number: l.Number, ValidTo: l.ValidTo, Active: l.Active}
	}
	return s.h.ApplyLicences(ctx, tid, e.LeadID.String(), ls, e.OccurredAtUTC)
}

// envelopeTenant refuses a payload naming another tenant than the message envelope.
func envelopeTenant(ctx context.Context, payload uuid.UUID) (tenancy.ID, error) {
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != payload.String() {
		return "", messaging.NonRetryable(fmt.Errorf("orders customer standing: envelope tenant %q does not match payload tenant %s", envelope, payload))
	}
	return envelope, nil
}

// CustomerStandingHandlers are the cqrs handlers of the subscriber.
func CustomerStandingHandlers(s *CustomerStandingSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerCloseRequested, s.HandleCloseRequested)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerReopened, s.HandleConverted)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerLicencesChanged, s.HandleLicencesChanged)),
	}
}
