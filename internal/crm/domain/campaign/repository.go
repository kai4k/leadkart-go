package campaign

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// Repository persists a company's campaigns.
type Repository interface {
	Add(ctx context.Context, c *Campaign) error

	// UpdateByID loads the campaign under a row lock, runs fn and stores it when fn answers true; ErrNotFound when the company has none.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Campaign) (bool, error)) error

	// GetByID reads a campaign; ErrNotFound when the company has none.
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Campaign, error)

	// ListPage is the company's campaigns, newest first.
	ListPage(ctx context.Context, tenantID tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*Campaign], error)

	// AddMany puts the company's leads among leadIDs into the campaign and counts those newly added.
	AddMany(ctx context.Context, tenantID tenancy.ID, id ID, leadIDs []crmlead.ID, byMembershipID string, now time.Time) (int, error)
}
