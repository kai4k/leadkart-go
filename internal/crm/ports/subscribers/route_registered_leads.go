package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HandlerRouteRegisteredLeads is the CI-stable handler name of the routing of new leads. DO NOT rename.
const HandlerRouteRegisteredLeads = "crm.subscribers.RouteRegisteredLeads"

// arch-test:idempotency-via-natural-key-precheck — a lead's pick is a unique row (tenant, lead): the routing that finds it recorded
// writes nothing and raises nothing, so a redelivery routes no lead twice.

// RouteRegisteredLeadsSubscriber routes the leads of `crm.leads_registered.v1` that came with no assignee: the company's rules pick a
// member for each, one transaction per lead (the rules are locked one lead at a time).
type RouteRegisteredLeadsSubscriber struct {
	route command.RouteLeadHandler
}

// NewRouteRegisteredLeadsSubscriber wires the subscriber.
func NewRouteRegisteredLeadsSubscriber(route command.RouteLeadHandler) *RouteRegisteredLeadsSubscriber {
	return &RouteRegisteredLeadsSubscriber{route: route}
}

// Handle is the typed handler for `crm.leads_registered.v1`. A lead that fails stops the batch with its error so the delivery is
// retried; the leads before it are decided already and meet their recorded pick.
func (s *RouteRegisteredLeadsSubscriber) Handle(ctx context.Context, evt *integrationevents.LeadsRegisteredV1) error {
	var errs []error
	importID := ""
	if evt.ImportID != uuid.Nil {
		importID = evt.ImportID.String()
	}
	for _, it := range evt.Items {
		if it.Assignee != [16]byte{} {
			continue
		}
		if err := s.route.Handle(ctx, command.RouteLeadCommand{TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadID: crmlead.ID(it.LeadID.String()), ImportID: importID}); err != nil {
			errs = append(errs, fmt.Errorf("lead %s: %w", it.LeadID, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("crm subscribers: route registered leads: %w", err)
	}
	return nil
}
