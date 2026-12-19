package rendition

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository stores renditions. A rendition is added once and never changed.
//
// arch-test:append-only table=documents.renditions — an archived document is never rewritten; a new version of its source is a new rendition, and the application role holds no UPDATE or DELETE on the table.
type Repository interface {
	// Add stores a rendition (ErrKeyTaken when its key already has one).
	Add(ctx context.Context, r *Rendition) error
	// GetByKey answers ErrNotFound when the key has none.
	GetByKey(ctx context.Context, tenantID tenant.ID, key Key) (*Rendition, error)
	// GetByID answers ErrNotFound when the company has no such rendition.
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Rendition, error)
}
