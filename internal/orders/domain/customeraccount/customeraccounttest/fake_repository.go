// Package customeraccounttest holds the in-memory customer account repository and credit
// position for unit tests.
package customeraccounttest

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// FakeRepository is a map-backed [customeraccount.Repository], one instance per test.
type FakeRepository struct {
	rows map[string]customeraccount.Snapshot
	// events are the Registered facts of every account stored, in order.
	events []customeraccount.Registered
}

// NewFakeRepository returns an empty repository: every customer reads as all defaults.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: map[string]customeraccount.Snapshot{}}
}

var _ customeraccount.Repository = (*FakeRepository)(nil)

func key2(tid tenancy.ID, lead string) string { return tid.String() + "/" + lead }

// GetByID returns the stored account or the all-defaults one.
func (r *FakeRepository) GetByID(_ context.Context, tid tenancy.ID, lead string) (*customeraccount.Account, error) {
	if s, ok := r.rows[key2(tid, lead)]; ok {
		return customeraccount.UnmarshalFromDB(s), nil
	}
	return customeraccount.NewAccount(tid, lead)
}

// AddMany stores imported accounts, all or none; an account already stored for a lead is refused (the
// table's primary key), and so is a source key another account carries ([customeraccount.ErrSourceKeyTaken],
// the unique index).
func (r *FakeRepository) AddMany(_ context.Context, tid tenancy.ID, accounts []*customeraccount.Account) error {
	seen := map[string]bool{}
	for _, a := range accounts {
		key := a.Origin().SourceKey
		if _, taken := r.rows[key2(tid, a.LeadID())]; taken || a.TenantID() != tid {
			return fmt.Errorf("fake customer accounts: lead %s has an account, or is of another company: %w", a.LeadID(), customeraccount.ErrAccountExists)
		}
		if key != "" && (seen[key] || r.byKey(tid, key) != "") {
			return fmt.Errorf("fake customer accounts: key %s: %w", key, customeraccount.ErrSourceKeyTaken)
		}
		seen[key] = true
	}
	for _, a := range accounts {
		_ = a.PullChanges()
		r.events = append(r.events, a.PullEvents()...)
		r.rows[key2(tid, a.LeadID())] = snapshotOf(tid, a)
	}
	return nil
}

// byKey is the lead of the account carrying source key in tid, "" when none does.
func (r *FakeRepository) byKey(tid tenancy.ID, sourceKey string) string {
	for _, s := range r.rows {
		if s.TenantID == tid && s.Origin.SourceKey == sourceKey {
			return s.LeadID
		}
	}
	return ""
}

// ListIDsBySourceKeys answers the stored accounts carrying one of keys.
func (r *FakeRepository) ListIDsBySourceKeys(_ context.Context, tid tenancy.ID, keys []string) (map[string]bulkimport.Known, error) {
	out := map[string]bulkimport.Known{}
	for _, k := range keys {
		if lead := r.byKey(tid, k); lead != "" {
			out[k] = bulkimport.Known{RecordID: lead, ImportID: r.rows[key2(tid, lead)].Origin.ImportID}
		}
	}
	return out, nil
}

// Registered is the Registered facts of every account stored, in order.
func (r *FakeRepository) Registered() []customeraccount.Registered {
	return append([]customeraccount.Registered(nil), r.events...)
}

// ListLeadIDsWithAccount answers the stored accounts among leadIDs.
func (r *FakeRepository) ListLeadIDsWithAccount(_ context.Context, tid tenancy.ID, leadIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, lead := range leadIDs {
		if _, ok := r.rows[key2(tid, lead)]; ok {
			out[lead] = true
		}
	}
	return out, nil
}

// ListTermsDays answers the stored accounts among leadIDs that set their own terms.
func (r *FakeRepository) ListTermsDays(_ context.Context, tid tenancy.ID, leadIDs []string) (map[string]int, error) {
	out := map[string]int{}
	for _, lead := range leadIDs {
		if s, ok := r.rows[key2(tid, lead)]; ok && s.TermsDays != nil {
			out[lead] = *s.TermsDays
		}
	}
	return out, nil
}

func snapshotOf(tid tenancy.ID, a *customeraccount.Account) customeraccount.Snapshot {
	return customeraccount.Snapshot{
		TenantID: tid, LeadID: a.LeadID(), TermsDays: a.TermsDays(), LimitPaise: a.LimitPaise(), Hold: a.Hold(),
		HoldReason: a.HoldReason(), PriceTier: a.PriceTier(), Version: a.Version(), UpdatedBy: a.UpdatedBy(), UpdatedAt: a.UpdatedAt(), Origin: a.Origin(),
	}
}

// UpdateByID runs fn on the account and stores it when fn says so.
func (r *FakeRepository) UpdateByID(ctx context.Context, tid tenancy.ID, lead string, expectedVersion int64, fn func(*customeraccount.Account) (bool, error)) error {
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
	r.events = append(r.events, a.PullEvents()...)
	r.rows[key2(tid, lead)] = snapshotOf(tid, a)
	return nil
}

// FakeExposure answers a fixed credit position per customer, counts the locks taken and records the overdue cutoff
// each read asked for.
type FakeExposure struct {
	ByLead        map[string]customeraccount.Exposure
	Locked        []string
	OverdueBefore []time.Time
}

// NewFakeExposure returns an empty position (nothing owed) for every customer.
func NewFakeExposure() *FakeExposure {
	return &FakeExposure{ByLead: map[string]customeraccount.Exposure{}}
}

var _ customeraccount.ExposureReader = (*FakeExposure)(nil)

// Exposure returns the position set for the lead and records the cutoff.
func (f *FakeExposure) Exposure(_ context.Context, _ tenancy.ID, lead string, overdueBefore time.Time) (customeraccount.Exposure, error) {
	f.OverdueBefore = append(f.OverdueBefore, overdueBefore)
	return f.ByLead[lead], nil
}

// LockMoney records the lock.
func (f *FakeExposure) LockMoney(_ context.Context, _ tenancy.ID, lead string) error {
	f.Locked = append(f.Locked, lead)
	return nil
}
