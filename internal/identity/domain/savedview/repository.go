package savedview

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// OwnerListLocker holds a lock on one member's views of one list until the ambient
// transaction ends, so two saves cannot both pass the cap.
type OwnerListLocker interface {
	LockOwnerList(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) error
}

// Repository persists views. Views are archived, never deleted.
type Repository interface {
	// CountLive counts one member's live views of one list.
	CountLive(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) (int, error)
	// Add stores a new view.
	Add(ctx context.Context, v *View) error
	// GetByID returns a view or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*View, error)
	// ListVisible returns the live views of a list that owner saved, and the team views the
	// managers saved. Unordered; at most [MaxLivePerList] per person named.
	ListVisible(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, managers []memberid.ID, listKey string) ([]*View, error)
	// UpdateByID locks the view, runs mutator and persists: (true, nil) persists,
	// (false, nil) is a no-op, an error rolls back. [ErrNotFound] when none.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, mutator func(*View) (bool, error)) error
}

// DefaultRepository persists each member's default view of each list.
type DefaultRepository interface {
	// Add stores a member's first default for a list, or [ErrAlreadyExists].
	Add(ctx context.Context, d *Default) error
	// GetByList returns the row or [ErrNotFound].
	GetByList(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) (*Default, error)
	// UpdateByKeys locks the row and runs mutator, like [Repository.UpdateByID].
	UpdateByKeys(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string, mutator func(*Default) (bool, error)) error
}
