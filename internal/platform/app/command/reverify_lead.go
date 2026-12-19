package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ReverifyLeadHandler moves a lead's verification time and consent to a re-verify's: ONE aggregate, the lead, in its own
// transaction, driven by platform.contact_reverified.v1. A re-verify at or before the lead's last verification changes nothing,
// which makes a repeated or late delivery safe.
type ReverifyLeadHandler struct {
	leads platformlead.Repository
}

// NewReverifyLeadHandler wires the handler.
func NewReverifyLeadHandler(leads platformlead.Repository) ReverifyLeadHandler {
	if leads == nil {
		panic("command: NewReverifyLeadHandler leads required")
	}
	return ReverifyLeadHandler{leads: leads}
}

// Handle reverifies the lead the event names.
func (h ReverifyLeadHandler) Handle(ctx context.Context, ev integrationevents.ContactReverifiedV1) error {
	at := ev.OccurredAtUTC
	err := h.leads.UpdateByID(ctx, platformlead.ID(ev.PlatformLeadID), func(l *platformlead.PlatformLead) (bool, error) {
		if !at.After(l.Listing().LastVerifiedAt) {
			return false, nil
		}
		consent := &platformlead.Consent{AskedBy: unverifiedcontact.MembershipID(ev.ConsentAskedBy), At: ev.ConsentAt}
		return true, l.Reverify(consent, at)
	})
	if err != nil {
		return fmt.Errorf("reverify lead: %w", err)
	}
	return nil
}
