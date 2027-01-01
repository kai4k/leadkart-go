package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// SetCategoryMutedCommand switches one category of the member's own notices off or on.
type SetCategoryMutedCommand struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Category     notification.Category
	Muted        bool
}

// SetCategoryMutedHandler stores the member's notification preferences.
type SetCategoryMutedHandler struct {
	repo notification.Repository
	now  func() time.Time
}

// NewSetCategoryMutedHandler wires the handler.
func NewSetCategoryMutedHandler(repo notification.Repository, now func() time.Time) SetCategoryMutedHandler {
	return SetCategoryMutedHandler{repo: repo, now: now}
}

// Handle refuses an unknown category and one that cannot be muted.
func (h SetCategoryMutedHandler) Handle(ctx context.Context, cmd SetCategoryMutedCommand) error {
	if !cmd.Category.Mutable() {
		return fmt.Errorf("%w: category %q cannot be muted", notification.ErrInvalid, cmd.Category)
	}
	if err := h.repo.UpdateByKeys(ctx, cmd.TenantID, cmd.MembershipID, cmd.Category, cmd.Muted, h.now()); err != nil {
		return fmt.Errorf("set category muted: %w", err)
	}
	return nil
}
