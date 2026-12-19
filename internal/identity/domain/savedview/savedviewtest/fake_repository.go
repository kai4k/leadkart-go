// Package savedviewtest is the in-memory fake of the saved view repositories.
package savedviewtest

import (
	"context"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is an in-memory [savedview.Repository].
type FakeRepository struct{ Views []*savedview.View }

var _ savedview.Repository = (*FakeRepository)(nil)

var _ savedview.OwnerListLocker = (*FakeRepository)(nil)

// LockOwnerList is a no-op.
func (*FakeRepository) LockOwnerList(context.Context, tenant.ID, membership.ID, string) error {
	return nil
}

// CountLive counts the owner's live views of the list.
func (f *FakeRepository) CountLive(_ context.Context, tenantID tenant.ID, owner membership.ID, listKey string) (int, error) {
	n := 0
	for _, v := range f.Views {
		if v.TenantID() == tenantID && v.Owner() == owner && v.ListKey() == listKey && !v.IsArchived() {
			n++
		}
	}
	return n, nil
}

// nameTaken is the unique live name per owner and list, whatever the case.
func (f *FakeRepository) nameTaken(v *savedview.View) bool {
	return !v.IsArchived() && slices.ContainsFunc(f.Views, func(o *savedview.View) bool {
		return o.ID() != v.ID() && !o.IsArchived() && o.TenantID() == v.TenantID() && o.Owner() == v.Owner() &&
			o.ListKey() == v.ListKey() && strings.ToLower(o.Name()) == strings.ToLower(v.Name())
	})
}

// Add stores the view.
func (f *FakeRepository) Add(_ context.Context, v *savedview.View) error {
	if f.nameTaken(v) {
		return savedview.ErrNameTaken
	}
	f.Views = append(f.Views, v)
	return nil
}

// GetByID finds a view.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id savedview.ID) (*savedview.View, error) {
	for _, v := range f.Views {
		if v.TenantID() == tenantID && v.ID() == id {
			return v, nil
		}
	}
	return nil, savedview.ErrNotFound
}

// ListVisible returns the owner's views and the managers' team views.
func (f *FakeRepository) ListVisible(_ context.Context, tenantID tenant.ID, owner membership.ID, managers []membership.ID, listKey string) ([]*savedview.View, error) {
	var out []*savedview.View
	for _, v := range f.Views {
		if v.TenantID() != tenantID || v.ListKey() != listKey || v.IsArchived() {
			continue
		}
		if v.Owner() == owner || (v.Visibility() == savedview.Team && slices.Contains(managers, v.Owner())) {
			out = append(out, v)
		}
	}
	return out, nil
}

// UpdateByID mutates a copy and keeps it only when the mutator says persist.
func (f *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id savedview.ID, mutator func(*savedview.View) (bool, error)) error {
	v, err := f.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	next := *v
	persist, err := mutator(&next)
	if err != nil || !persist {
		return err
	}
	if f.nameTaken(&next) {
		return savedview.ErrNameTaken
	}
	*v = next
	return nil
}

// FakeDefaultRepository is an in-memory [savedview.DefaultRepository].
type FakeDefaultRepository struct{ Rows []*savedview.Default }

var _ savedview.DefaultRepository = (*FakeDefaultRepository)(nil)

// Add stores a first default.
func (f *FakeDefaultRepository) Add(ctx context.Context, d *savedview.Default) error {
	if _, err := f.GetByList(ctx, d.TenantID(), d.Owner(), d.ListKey()); err == nil {
		return savedview.ErrAlreadyExists
	}
	f.Rows = append(f.Rows, d)
	return nil
}

// GetByList finds a member's row for a list.
func (f *FakeDefaultRepository) GetByList(_ context.Context, tenantID tenant.ID, owner membership.ID, listKey string) (*savedview.Default, error) {
	for _, d := range f.Rows {
		if d.TenantID() == tenantID && d.Owner() == owner && d.ListKey() == listKey {
			return d, nil
		}
	}
	return nil, savedview.ErrNotFound
}

// UpdateByKeys mutates a copy and keeps it only when the mutator says persist.
func (f *FakeDefaultRepository) UpdateByKeys(ctx context.Context, tenantID tenant.ID, owner membership.ID, listKey string, mutator func(*savedview.Default) (bool, error)) error {
	d, err := f.GetByList(ctx, tenantID, owner, listKey)
	if err != nil {
		return err
	}
	next := *d
	persist, err := mutator(&next)
	if err != nil || !persist {
		return err
	}
	*d = next
	return nil
}
