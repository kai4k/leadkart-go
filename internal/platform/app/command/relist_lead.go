package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrAlreadyListed says the lead is on the marketplace already; HTTP maps to 409.
var ErrAlreadyListed = errors.New("relist lead: already listed")

// RelistLeadCommand puts an unlisted lead back on the marketplace.
type RelistLeadCommand struct {
	LeadID platformlead.ID
	Reason string
}

// RelistLeadHandler relists a lead: ONE aggregate. It refuses a lead that is listed, and one whose number carries the
// do-not-contact mark (lifting the mark lists nothing, a person relists once it is lifted).
type RelistLeadHandler struct {
	leads platformlead.Repository
	now   func() time.Time
}

// NewRelistLeadHandler wires the handler.
func NewRelistLeadHandler(leads platformlead.Repository, now func() time.Time) RelistLeadHandler {
	if leads == nil || now == nil {
		panic("command: NewRelistLeadHandler all dependencies required")
	}
	return RelistLeadHandler{leads: leads, now: now}
}

// Handle relists the lead.
func (h RelistLeadHandler) Handle(ctx context.Context, cmd RelistLeadCommand) error {
	if err := checkStaffReason(cmd.Reason); err != nil {
		return err
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.LeadID, func(l *platformlead.PlatformLead) (bool, error) {
		if l.ListingState() == platformlead.Listed {
			return false, ErrAlreadyListed
		}
		if l.DoNotContactOn() {
			return false, fmt.Errorf("%w: cannot relist a lead whose number is marked", unverifiedcontact.ErrDoNotContact)
		}
		l.Relist(now)
		return true, nil
	})
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) || errors.Is(err, ErrAlreadyListed) || errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			return err
		}
		return fmt.Errorf("relist lead: %w", err)
	}
	return nil
}
