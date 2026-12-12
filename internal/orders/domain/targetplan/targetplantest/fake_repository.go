// Package targetplantest holds the in-memory [targetplan.Repository] for unit tests.
package targetplantest

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// FakeRepository keeps the stored plans in memory with the repository's contract, one instance
// per test. Stored is keyed by member id + period. Stale names the member-months a concurrent
// first save "already stored" (the repository's [targetplan.StaleError]); Months records the
// periods asked, in order.
type FakeRepository struct {
	Stored map[string]*targetplan.Plan
	Stale  map[string]int
	Months []targetplan.Period
}

var _ targetplan.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Stored: map[string]*targetplan.Plan{}}
}

// UpdateByPeriod satisfies [targetplan.Repository].
func (f *FakeRepository) UpdateByPeriod(_ context.Context, tn tenant.ID, period targetplan.Period, members []membership.ID, fn func(map[membership.ID]*targetplan.Plan) (bool, error)) error {
	f.Months = append(f.Months, period)
	m := map[membership.ID]*targetplan.Plan{}
	for _, id := range members {
		if p, ok := f.Stored[string(id)+period.String()]; ok {
			m[id] = targetplan.UnmarshalFromDB(targetplan.Snapshot{TenantID: tn, ID: p.ID(), MembershipID: id, Period: period, ValuePaise: p.ValuePaise(), Lines: p.Lines(), Version: p.Version()})
			continue
		}
		p, _ := targetplan.New(tn, fmt.Sprintf("plan-%d", len(f.Stored)+1), id, period)
		m[id] = p
	}
	ok, err := fn(m)
	if err != nil || !ok {
		return err
	}
	for id, p := range m {
		if v, lost := f.Stale[string(id)+period.String()]; lost && p.Version() == 1 {
			return &targetplan.StaleError{MembershipID: id, Period: period, CurrentVersion: v}
		}
	}
	for id, p := range m {
		if p.TakeChange() != nil {
			f.Stored[string(id)+period.String()] = p
		}
	}
	return nil
}

// UpdateByID satisfies [targetplan.Repository]: it finds the plan by its id, lets fn change it
// and keeps the change only when fn answers true.
func (f *FakeRepository) UpdateByID(_ context.Context, _ tenant.ID, id string, fn func(*targetplan.Plan) (bool, error)) error {
	for key, p := range f.Stored {
		if p.ID() != id {
			continue
		}
		copied := targetplan.UnmarshalFromDB(targetplan.Snapshot{TenantID: p.TenantID(), ID: p.ID(), MembershipID: p.MembershipID(), Period: p.Period(), ValuePaise: p.ValuePaise(), Lines: p.Lines(), Version: p.Version()})
		persist, err := fn(copied)
		if err != nil || !persist {
			return err
		}
		if copied.TakeChange() != nil {
			f.Stored[key] = copied
		}
		return nil
	}
	return targetplan.ErrNotFound
}
