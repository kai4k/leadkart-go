// Package chequetest holds the in-memory [cheque.Repository] for unit tests.
package chequetest

import (
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

// FakeRepository is a map-backed repository, one instance per test. Rows are stored as
// snapshots, so a mutation that is not persisted by UpdateByID is not visible to the next read,
// as in the real one.
type FakeRepository struct {
	rows map[cheque.ID]cheque.Snapshot
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: map[cheque.ID]cheque.Snapshot{}}
}

var _ cheque.Repository = (*FakeRepository)(nil)

func snapshotOf(c *cheque.Cheque) cheque.Snapshot {
	return cheque.Snapshot{
		ID: c.ID(), TenantID: c.TenantID(), CustomerLeadID: c.CustomerLeadID(), Number: c.Number(),
		DraweeBank: c.DraweeBank(), DraweeIFSC: c.DraweeIFSC(), DraweeMICR: c.DraweeMICR(), DrawerName: c.DrawerName(),
		AmountPaise: c.AmountPaise(), ChequeDate: c.ChequeDate(), ReceivedOn: c.ReceivedOn(), State: c.State(),
		Presentations: c.Presentations(), DepositedOn: c.DepositedOn(), ClearedOn: c.ClearedOn(), BouncedOn: c.BouncedOn(),
		ReturnedOn: c.ReturnedOn(), ReturnedReason: c.ReturnedReason(), Notes: c.Notes(),
		Allocations: c.Allocations(), Returns: c.Returns(), Corrections: c.Corrections(), CreatedBy: c.CreatedBy(), RecordedAt: c.RecordedAt(),
	}
}

// Add stores c, refusing a second active cheque with the same (bank, number).
func (r *FakeRepository) Add(_ context.Context, c *cheque.Cheque) error {
	for _, s := range r.rows {
		if s.TenantID == c.TenantID() && s.State != cheque.StateReturned &&
			cheque.DraweeKey(s.DraweeBank) == c.DraweeKey() && s.Number == c.Number() {
			return cheque.ErrDuplicate
		}
	}
	_ = c.PullEvents()
	r.rows[c.ID()] = snapshotOf(c)
	return nil
}

// GetByID returns the cheque.
func (r *FakeRepository) GetByID(_ context.Context, tid tenancy.ID, id cheque.ID) (*cheque.Cheque, error) {
	s, ok := r.rows[id]
	if !ok || s.TenantID != tid {
		return nil, cheque.ErrNotFound
	}
	return cheque.UnmarshalFromDB(s), nil
}

// ListByIDs returns the named cheques of the tenant in id order; an unknown id is absent.
func (r *FakeRepository) ListByIDs(_ context.Context, tid tenancy.ID, ids []cheque.ID) ([]*cheque.Cheque, error) {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	var out []*cheque.Cheque
	for _, id := range slices.Compact(sorted) {
		if s, ok := r.rows[id]; ok && s.TenantID == tid {
			out = append(out, cheque.UnmarshalFromDB(s))
		}
	}
	return out, nil
}

// UpdateByID runs fn on a copy and stores it when fn says so.
func (r *FakeRepository) UpdateByID(_ context.Context, tid tenancy.ID, id cheque.ID, fn func(*cheque.Cheque) (bool, error)) error {
	s, ok := r.rows[id]
	if !ok || s.TenantID != tid {
		return cheque.ErrNotFound
	}
	c := cheque.UnmarshalFromDB(s)
	persist, err := fn(c)
	if err != nil || !persist {
		return err
	}
	_ = c.PullEvents()
	r.rows[id] = snapshotOf(c)
	return nil
}
