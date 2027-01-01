package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// SavedSearchMatch is a member whose saved search matches a new marketplace lead.
type SavedSearchMatch struct {
	TenantID tenancy.ID
	Member   memberid.ID
	Search   string
}

// SavedSearchMatcher finds the saved searches a marketplace lead matches, among members who may
// still browse it.
type SavedSearchMatcher interface {
	SavedSearchMatches(ctx context.Context, leadID string) ([]SavedSearchMatch, error)
}
