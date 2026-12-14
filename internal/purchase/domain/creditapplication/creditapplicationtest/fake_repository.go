// Package creditapplicationtest provides the in-memory FakeRepository implementing [creditapplication.Repository]
// (append-only): rows are kept by id, a second reversal of one application is ErrAlreadyReversed and writes
// nothing, and the events drained on Add are kept in Events. One fake per test: it carries no lock, so it must not be
// shared across parallel tests.
package creditapplicationtest

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// FakeRepository is the in-memory [creditapplication.Repository].
type FakeRepository struct {
	// Rows is the store by id, as written (ReversedByID is worked out on read, as the adapter does).
	Rows map[creditapplication.ID]*creditapplication.Application
	// Batches counts the batches added.
	Batches int
	// Events is every event the added batches recorded, in the order they were added.
	Events []creditapplication.Event
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Rows: map[creditapplication.ID]*creditapplication.Application{}}
}

var _ creditapplication.Repository = (*FakeRepository)(nil)

// Add stores the batch's entries, all or none: a reversal of an application another entry already reverses
// (the unique key on (tenant_id, reverses_id)) is creditapplication.ErrAlreadyReversed.
func (r *FakeRepository) Add(_ context.Context, b *creditapplication.Batch) error {
	apps := b.Applications()
	for _, a := range apps {
		if _, taken := r.Rows[a.ID()]; taken {
			return fmt.Errorf("creditapplicationtest: duplicate id %s", a.ID())
		}
		if a.ReversesID() == "" {
			continue
		}
		if by := r.reversalOf(a.TenantID(), a.ReversesID()); by != "" {
			return fmt.Errorf("%w: %s by %s", creditapplication.ErrAlreadyReversed, a.ReversesID(), by)
		}
	}
	for _, a := range apps {
		r.Rows[a.ID()] = a
	}
	r.Batches++
	r.Events = append(r.Events, b.PullEvents()...)
	return nil
}

// GetByID returns the tenant's entry with its ReversedByID, or creditapplication.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id creditapplication.ID) (*creditapplication.Application, error) {
	a, ok := r.Rows[id]
	if !ok || a.TenantID() != tenantID {
		return nil, creditapplication.ErrNotFound
	}
	return r.read(a), nil
}

// ListLiveBySource returns the source's applications neither reversals nor reversed, in id order.
func (r *FakeRepository) ListLiveBySource(_ context.Context, tenantID tenant.ID, sourceID string) ([]*creditapplication.Application, error) {
	out := []*creditapplication.Application{}
	for _, a := range r.Rows {
		if a.TenantID() == tenantID && a.SourceID() == sourceID && a.ReversesID() == "" && r.reversalOf(tenantID, a.ID()) == "" {
			out = append(out, r.read(a))
		}
	}
	slices.SortFunc(out, func(x, y *creditapplication.Application) int { return cmp.Compare(x.ID(), y.ID()) })
	return out, nil
}

// reversalOf is the id of the entry reversing id, or "".
func (r *FakeRepository) reversalOf(tenantID tenant.ID, id creditapplication.ID) creditapplication.ID {
	for _, a := range r.Rows {
		if a.TenantID() == tenantID && a.ReversesID() == id {
			return a.ID()
		}
	}
	return ""
}

// read rehydrates a stored entry with its ReversedByID, as the adapter's read does.
func (r *FakeRepository) read(a *creditapplication.Application) *creditapplication.Application {
	return creditapplication.UnmarshalFromDB(creditapplication.Snapshot{ID: a.ID(), TenantID: a.TenantID(), PartyID: a.PartyID(),
		SourceKind: a.SourceKind(), SourceID: a.SourceID(), TargetKind: a.TargetKind(), TargetID: a.TargetID(), AmountPaise: a.AmountPaise(),
		ReversesID: a.ReversesID(), Reason: a.Reason(), AppliedOn: a.AppliedOn(), CreatedAt: a.CreatedAt(), Author: a.Author(),
		ReversedByID: r.reversalOf(a.TenantID(), a.ID())})
}
