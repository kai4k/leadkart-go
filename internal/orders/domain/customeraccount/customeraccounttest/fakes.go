// Package customeraccounttest holds the in-memory customer account repository and credit
// position for unit tests.
package customeraccounttest

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// FakeRepository is a map-backed [customeraccount.Repository], one instance per test.
type FakeRepository struct {
	rows map[string]customeraccount.Snapshot
}

// NewFakeRepository returns an empty repository: every customer reads as all defaults.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: map[string]customeraccount.Snapshot{}}
}

var _ customeraccount.Repository = (*FakeRepository)(nil)

func key(tid tenant.ID, lead string) string { return tid.String() + "/" + lead }

// GetByID returns the stored account or the all-defaults one.
func (r *FakeRepository) GetByID(_ context.Context, tid tenant.ID, lead string) (*customeraccount.Account, error) {
	if s, ok := r.rows[key(tid, lead)]; ok {
		return customeraccount.UnmarshalFromDB(s), nil
	}
	return customeraccount.NewAccount(tid, lead)
}

// AddMany stores imported accounts, all or none; an account already stored for a lead is refused (the
// table's primary key).
func (r *FakeRepository) AddMany(_ context.Context, tid tenant.ID, accounts []*customeraccount.Account) error {
	for _, a := range accounts {
		if _, taken := r.rows[key(tid, a.LeadID())]; taken || a.TenantID() != tid {
			return fmt.Errorf("fake customer accounts: lead %s has an account, or is of another company", a.LeadID())
		}
	}
	for _, a := range accounts {
		_ = a.PullChanges()
		r.rows[key(tid, a.LeadID())] = snapshotOf(tid, a)
	}
	return nil
}

// ListTermsDays answers the stored accounts among leadIDs that set their own terms.
func (r *FakeRepository) ListTermsDays(_ context.Context, tid tenant.ID, leadIDs []string) (map[string]int, error) {
	out := map[string]int{}
	for _, lead := range leadIDs {
		if s, ok := r.rows[key(tid, lead)]; ok && s.TermsDays != nil {
			out[lead] = *s.TermsDays
		}
	}
	return out, nil
}

func snapshotOf(tid tenant.ID, a *customeraccount.Account) customeraccount.Snapshot {
	return customeraccount.Snapshot{
		TenantID: tid, LeadID: a.LeadID(), TermsDays: a.TermsDays(), LimitPaise: a.LimitPaise(), Hold: a.Hold(),
		HoldReason: a.HoldReason(), Version: a.Version(), UpdatedBy: a.UpdatedBy(), UpdatedAt: a.UpdatedAt(),
	}
}

// UpdateByID runs fn on the account and stores it when fn says so.
func (r *FakeRepository) UpdateByID(ctx context.Context, tid tenant.ID, lead string, expectedVersion int64, fn func(*customeraccount.Account) (bool, error)) error {
	a, err := r.GetByID(ctx, tid, lead)
	if err != nil {
		return err
	}
	if expectedVersion >= 0 && a.Version() != expectedVersion {
		return customeraccount.ErrVersionConflict
	}
	persist, err := fn(a)
	if err != nil || !persist {
		return err
	}
	_ = a.PullChanges()
	r.rows[key(tid, lead)] = snapshotOf(tid, a)
	return nil
}

// FakeExposure answers a fixed credit position per customer and counts the locks taken.
type FakeExposure struct {
	ByLead map[string]customeraccount.Exposure
	Locked []string
}

// NewFakeExposure returns an empty position (nothing owed) for every customer.
func NewFakeExposure() *FakeExposure {
	return &FakeExposure{ByLead: map[string]customeraccount.Exposure{}}
}

var _ customeraccount.ExposureReader = (*FakeExposure)(nil)

// Exposure returns the position set for the lead.
func (f *FakeExposure) Exposure(_ context.Context, _ tenant.ID, lead string, _ time.Time) (customeraccount.Exposure, error) {
	return f.ByLead[lead], nil
}

// LockCredit records the lock.
func (f *FakeExposure) LockCredit(_ context.Context, _ tenant.ID, lead string) error {
	f.Locked = append(f.Locked, lead)
	return nil
}
