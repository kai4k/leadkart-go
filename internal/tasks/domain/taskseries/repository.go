package taskseries

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Repository persists series and drains their events into the outbox in the same transaction.
type Repository interface {
	Add(ctx context.Context, s *Series) error
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Series, error)
	// UpdateByID commits when updateFn returns (true, nil). It returns [ErrNotFound] for an unknown id.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, updateFn func(*Series) (bool, error)) error
}

// The list's sorts.
const (
	OrderByNext  = "next:asc"
	OrderByTitle = "title:asc"
)

// ListFilter narrows the list. A nil Visible is the whole company; otherwise a series shows when its
// assignee is in Visible or CreatedBy made it.
type ListFilter struct {
	Order     string
	Active    *bool
	Assignees []string
	Visible   []string
	CreatedBy string
}

// Page is one page of series.
type Page = pagination.Page[*Series]
