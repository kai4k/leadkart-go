// Package bankaccounttest holds the in-memory [bankaccount.Repository] for unit tests.
package bankaccounttest

import (
	"context"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is a map-backed repository, one instance per test. Rows are stored as snapshots, so a
// mutation that is not persisted by UpdateByID is not visible to the next read, as in the real one.
type FakeRepository struct {
	rows map[bankaccount.ID]bankaccount.Snapshot
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: map[bankaccount.ID]bankaccount.Snapshot{}}
}

var _ bankaccount.Repository = (*FakeRepository)(nil)

func snapshotOf(a *bankaccount.Account) bankaccount.Snapshot {
	return bankaccount.Snapshot{
		ID: a.ID(), TenantID: a.TenantID(), Fields: a.Fields(), Active: a.Active(),
		CreatedAt: a.CreatedAt(), UpdatedAt: a.UpdatedAt(), CreatedBy: a.CreatedBy(),
	}
}

// Add stores a.
func (r *FakeRepository) Add(_ context.Context, a *bankaccount.Account) error {
	r.rows[a.ID()] = snapshotOf(a)
	return nil
}

// GetByID returns the account.
func (r *FakeRepository) GetByID(_ context.Context, tid tenant.ID, id bankaccount.ID) (*bankaccount.Account, error) {
	s, ok := r.rows[id]
	if !ok || s.TenantID != tid {
		return nil, bankaccount.ErrNotFound
	}
	return bankaccount.UnmarshalFromDB(s), nil
}

// UpdateByID runs fn on a copy and stores it when fn says so.
func (r *FakeRepository) UpdateByID(ctx context.Context, tid tenant.ID, id bankaccount.ID, fn func(*bankaccount.Account) (bool, error)) error {
	a, err := r.GetByID(ctx, tid, id)
	if err != nil {
		return err
	}
	persist, err := fn(a)
	if err != nil || !persist {
		return err
	}
	r.rows[id] = snapshotOf(a)
	return nil
}

// List returns the tenant's accounts, active first, then by name.
func (r *FakeRepository) List(_ context.Context, tid tenant.ID) ([]*bankaccount.Account, error) {
	var out []*bankaccount.Account
	for _, s := range r.rows {
		if s.TenantID == tid {
			out = append(out, bankaccount.UnmarshalFromDB(s))
		}
	}
	slices.SortFunc(out, func(a, b *bankaccount.Account) int {
		if a.Active() != b.Active() {
			if a.Active() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Fields().Name, b.Fields().Name)
	})
	return out, nil
}
