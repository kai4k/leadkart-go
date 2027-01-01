package employeedocument

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Repository stores documents with their events.
type Repository interface {
	// Add is ErrFileAttached when the file is already a document of the company, and ErrTooMany when the
	// member already keeps MaxActive active documents, counted under a lock with the insert.
	Add(ctx context.Context, d *Document) error
	// GetByID is ErrNotFound when the company has no such document.
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Document, error)
	// UpdateByID stores the document when updateFn reports true.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, updateFn func(*Document) (bool, error)) error
	// ListByMember answers the active or the archived documents, newest first.
	ListByMember(ctx context.Context, tenantID tenancy.ID, member memberid.ID, archived bool, limit int) ([]*Document, error)
}
