package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// UnlistLeadCommand takes a lead off the marketplace with a reason.
type UnlistLeadCommand struct {
	LeadID platformlead.ID
	Reason string
}

// UnlistLeadHandler unlists a lead. Unlisting an unlisted lead changes nothing, so a replayed delivery persists nothing; a
// purchase already made is untouched (the company that owns the lead keeps it).
type UnlistLeadHandler struct {
	leads platformlead.Repository
	now   func() time.Time
}

// NewUnlistLeadHandler wires the handler.
func NewUnlistLeadHandler(leads platformlead.Repository, now func() time.Time) UnlistLeadHandler {
	if now == nil {
		panic("command: NewUnlistLeadHandler now required")
	}
	return UnlistLeadHandler{leads: leads, now: now}
}

// Handle unlists the lead.
func (h UnlistLeadHandler) Handle(ctx context.Context, cmd UnlistLeadCommand) error {
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.LeadID, func(l *platformlead.PlatformLead) (bool, error) {
		if l.ListingState() == platformlead.Unlisted {
			return false, nil
		}
		return true, l.Unlist(cmd.Reason, now)
	})
	if err != nil {
		return fmt.Errorf("unlist lead: %w", err)
	}
	return nil
}
