package sharelink

import (
	"context"
	"crypto/sha256"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ListLimit is how many links of one document a list answers.
const ListLimit = 50

// Repository stores share links.
type Repository interface {
	// Add stores a link.
	Add(ctx context.Context, l *ShareLink) error
	// GetByID answers ErrNotFound when the company has no such link.
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*ShareLink, error)
	// GetByTokenHash answers the link a token opens, or ErrNotFound. It is the one read across
	// companies: one row by a unique key, asked before the company is known.
	GetByTokenHash(ctx context.Context, hash [sha256.Size]byte) (*ShareLink, error)
	// ListBySource answers the links of one document, newest first, at most limit (1 to ListLimit+1,
	// the extra one telling a caller there are more).
	ListBySource(ctx context.Context, tenantID tenant.ID, k kind.Slug, sourceID string, limit int) ([]*ShareLink, error)
	// UpdateByID applies fn under a lock of the row and stores it when fn answers true.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*ShareLink) (bool, error)) error
}
