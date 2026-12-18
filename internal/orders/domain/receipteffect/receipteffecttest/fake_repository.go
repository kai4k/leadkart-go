// Package receipteffecttest provides the in-memory FakeRepository implementing [receipteffect.Repository]: one outcome
// per (tenant, receipt), a second is receipteffect.ErrAlreadyRecorded. One fake per test: it carries no lock.
package receipteffecttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

type key struct {
	tenant  tenant.ID
	receipt receipteffect.ID
}

// FakeRepository is the in-memory [receipteffect.Repository].
type FakeRepository struct {
	effects map[key]*receipteffect.Effect
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{effects: map[key]*receipteffect.Effect{}}
}

var _ receipteffect.Repository = (*FakeRepository)(nil)

// Add stores the outcome; a second outcome for one receipt is receipteffect.ErrAlreadyRecorded.
func (r *FakeRepository) Add(_ context.Context, e *receipteffect.Effect) error {
	k := key{e.TenantID(), e.ReceiptID()}
	if _, taken := r.effects[k]; taken {
		return receipteffect.ErrAlreadyRecorded
	}
	r.effects[k] = e
	return nil
}

// GetByID returns the outcome of the receipt's cancel, or receipteffect.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, receiptID receipteffect.ID) (*receipteffect.Effect, error) {
	e, ok := r.effects[key{tenantID, receiptID}]
	if !ok {
		return nil, receipteffect.ErrNotFound
	}
	return e, nil
}

// Len is the number of outcomes stored.
func (r *FakeRepository) Len() int { return len(r.effects) }

// FakeDismissals is the in-memory [receipteffect.DismissalWriter] over a [FakeRepository]: a dismissal shows on its outcome.
type FakeDismissals struct{ effects *FakeRepository }

// NewFakeDismissals returns the dismissals of effects.
func NewFakeDismissals(effects *FakeRepository) *FakeDismissals {
	return &FakeDismissals{effects: effects}
}

var _ receipteffect.DismissalWriter = (*FakeDismissals)(nil)

// Add records the dismissal of the receipt's failed notice; a second one is receipteffect.ErrAlreadyDismissed, and a receipt
// with no outcome receipteffect.ErrNotFound.
func (f *FakeDismissals) Add(_ context.Context, d receipteffect.Dismissal) error {
	k := key{d.TenantID(), d.ReceiptID()}
	e, ok := f.effects.effects[k]
	if !ok {
		return receipteffect.ErrNotFound
	}
	if e.Dismissal() != nil {
		return receipteffect.ErrAlreadyDismissed
	}
	f.effects.effects[k] = receipteffect.UnmarshalFromDB(receipteffect.Snapshot{ReceiptID: e.ReceiptID(), TenantID: e.TenantID(), OrderID: e.OrderID(),
		Status: e.Status(), Reason: e.Reason(), OrderState: e.OrderState(), OccurredAt: e.OccurredAt(), By: e.By(), Dismissal: &d})
	return nil
}
