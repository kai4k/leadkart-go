// Package tokenanswertest provides the in-memory FakeRepository implementing [tokenanswer.Repository]: one answer per
// (tenant, receipt), a second is tokenanswer.ErrAlreadyAnswered. One fake per test: it carries no lock.
package tokenanswertest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer"
)

type key struct {
	tenant  tenant.ID
	receipt tokenanswer.ID
}

// FakeRepository is the in-memory [tokenanswer.Repository].
type FakeRepository struct {
	answers map[key]*tokenanswer.Answer
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{answers: map[key]*tokenanswer.Answer{}}
}

var _ tokenanswer.Repository = (*FakeRepository)(nil)

// Add stores the answer; a second answer to one receipt is tokenanswer.ErrAlreadyAnswered.
func (r *FakeRepository) Add(_ context.Context, a *tokenanswer.Answer) error {
	k := key{a.TenantID(), a.ReceiptID()}
	if _, taken := r.answers[k]; taken {
		return tokenanswer.ErrAlreadyAnswered
	}
	r.answers[k] = a
	return nil
}

// GetByID returns the answer to the receipt, or tokenanswer.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, receiptID tokenanswer.ID) (*tokenanswer.Answer, error) {
	a, ok := r.answers[key{tenantID, receiptID}]
	if !ok {
		return nil, tokenanswer.ErrNotFound
	}
	return a, nil
}

// Len is the number of answers stored.
func (r *FakeRepository) Len() int { return len(r.answers) }
