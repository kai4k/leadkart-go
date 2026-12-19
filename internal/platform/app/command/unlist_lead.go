package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// ErrAlreadyUnlisted says the lead is off the marketplace already; HTTP maps to 409.
var ErrAlreadyUnlisted = errors.New("unlist lead: already unlisted")

// UnlistLeadCommand takes a lead off the marketplace with a reason.
type UnlistLeadCommand struct {
	LeadID platformlead.ID
	Reason string
	// RefuseIfUnlisted is staff's own unlist: an unlisted lead is [ErrAlreadyUnlisted] and the reason is a field refusal. The
	// do-not-contact follow leaves it off, so a repeated delivery stays a no-op.
	RefuseIfUnlisted bool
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
	if cmd.RefuseIfUnlisted {
		if err := checkStaffReason(cmd.Reason); err != nil {
			return err
		}
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.LeadID, func(l *platformlead.PlatformLead) (bool, error) {
		if l.ListingState() == platformlead.Unlisted {
			if cmd.RefuseIfUnlisted {
				return false, ErrAlreadyUnlisted
			}
			return false, nil
		}
		return true, l.Unlist(cmd.Reason, now)
	})
	if err != nil {
		if errors.Is(err, ErrAlreadyUnlisted) || errors.Is(err, platformlead.ErrNotFound) {
			return err
		}
		return fmt.Errorf("unlist lead: %w", err)
	}
	return nil
}
