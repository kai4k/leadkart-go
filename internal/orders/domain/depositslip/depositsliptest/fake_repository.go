// Package depositsliptest holds the in-memory [depositslip.Repository] for unit tests.
package depositsliptest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// FakeRepository is a map-backed repository, one instance per test. Rows are stored as snapshots, so a
// mutation that is not persisted by UpdateByID is not visible to the next read, as in the real one. It
// enforces the real index's rule that a cheque is on at most one draft slip.
type FakeRepository struct {
	rows map[depositslip.ID]depositslip.Snapshot
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: map[depositslip.ID]depositslip.Snapshot{}}
}

var _ depositslip.Repository = (*FakeRepository)(nil)

func snapshotOf(s *depositslip.Slip) depositslip.Snapshot {
	return depositslip.Snapshot{
		ID: s.ID(), TenantID: s.TenantID(), NumberSeq: s.NumberSeq(), BankAccountID: s.BankAccountID(), BankLabel: s.BankLabel(),
		State: s.State(), DepositOn: s.DepositOn(), Lines: s.Lines(), CreatedBy: s.CreatedBy(), CreatedAt: s.CreatedAt(), UpdatedAt: s.UpdatedAt(),
	}
}

func (r *FakeRepository) onOtherDraft(s *depositslip.Slip) bool {
	for id, other := range r.rows {
		if id == s.ID() || other.TenantID != s.TenantID() || other.State != depositslip.StateDraft {
			continue
		}
		for _, o := range other.Lines {
			for _, l := range s.Lines() {
				if o.ChequeID == l.ChequeID {
					return true
				}
			}
		}
	}
	return false
}

// OpenSlipOf answers the draft slip a cheque is on (the command package's OpenSlipReader).
func (r *FakeRepository) OpenSlipOf(_ context.Context, tid tenant.ID, chequeID cheque.ID) (string, bool, error) {
	for _, s := range r.rows {
		if s.TenantID != tid || s.State != depositslip.StateDraft {
			continue
		}
		for _, l := range s.Lines {
			if l.ChequeID == chequeID.String() {
				return documentnumber.Format(documentnumber.KindDepositSlip, s.NumberSeq), true, nil
			}
		}
	}
	return "", false, nil
}

// Add stores s.
func (r *FakeRepository) Add(_ context.Context, s *depositslip.Slip) error {
	if s.State() == depositslip.StateDraft && r.onOtherDraft(s) {
		return depositslip.ErrChequeOnOpenSlip
	}
	r.rows[s.ID()] = snapshotOf(s)
	return nil
}

// GetByID returns the slip.
func (r *FakeRepository) GetByID(_ context.Context, tid tenant.ID, id depositslip.ID) (*depositslip.Slip, error) {
	s, ok := r.rows[id]
	if !ok || s.TenantID != tid {
		return nil, depositslip.ErrNotFound
	}
	return depositslip.UnmarshalFromDB(s), nil
}

// UpdateByID runs fn on a copy and stores it when fn says so.
func (r *FakeRepository) UpdateByID(ctx context.Context, tid tenant.ID, id depositslip.ID, fn func(*depositslip.Slip) (bool, error)) error {
	s, err := r.GetByID(ctx, tid, id)
	if err != nil {
		return err
	}
	persist, err := fn(s)
	if err != nil || !persist {
		return err
	}
	if s.State() == depositslip.StateDraft && r.onOtherDraft(s) {
		return depositslip.ErrChequeOnOpenSlip
	}
	r.rows[id] = snapshotOf(s)
	return nil
}
