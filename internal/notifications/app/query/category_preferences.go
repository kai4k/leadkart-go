package query

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// CategoryPreferencesQuery asks for the member's setting of every category.
type CategoryPreferencesQuery struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
}

// CategoryPreference is one category and whether the member switched it off.
type CategoryPreference struct {
	Category string
	Muted    bool
	Mutable  bool
}

// CategoryPreferencesHandler lists the member's notification preferences.
type CategoryPreferencesHandler struct{ repo MutedCategoryLister }

// NewCategoryPreferencesHandler wires the handler.
func NewCategoryPreferencesHandler(repo MutedCategoryLister) CategoryPreferencesHandler {
	return CategoryPreferencesHandler{repo: repo}
}

// Handle lists every category of the catalogue.
func (h CategoryPreferencesHandler) Handle(ctx context.Context, q CategoryPreferencesQuery) ([]CategoryPreference, error) {
	muted, err := h.repo.ListMuted(ctx, q.TenantID, q.MembershipID)
	if err != nil {
		return nil, fmt.Errorf("category preferences: %w", err)
	}
	all := notification.Categories()
	out := make([]CategoryPreference, 0, len(all))
	for _, c := range all {
		out = append(out, CategoryPreference{Category: c.String(), Muted: slices.Contains(muted, c), Mutable: c.Mutable()})
	}
	return out, nil
}
