// Package mfatest provides the in-memory FakeRepository implementing [mfa.Repository] and a FakeBox
// implementing [mfa.SecretBox] (ADR 0062: a faithful fake, one per test).
package mfatest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// FakeRepository honours the contract: one live factor per person; UpdateByID stores what fn changed
// only when it answers true.
type FakeRepository struct {
	factors map[string]*mfa.Factor
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{factors: map[string]*mfa.Factor{}} }

var _ mfa.Repository = (*FakeRepository)(nil)

// Add satisfies [mfa.Repository].
func (r *FakeRepository) Add(_ context.Context, f *mfa.Factor) error {
	for _, got := range r.factors {
		if got.PersonID() == f.PersonID() && !got.IsRevoked() {
			return mfa.ErrLiveFactorExists
		}
	}
	r.factors[f.ID()] = clone(f)
	return nil
}

// UpdateByID satisfies [mfa.Repository].
func (r *FakeRepository) UpdateByID(_ context.Context, id string, fn func(*mfa.Factor) (bool, error)) error {
	got, ok := r.factors[id]
	if !ok {
		return mfa.ErrFactorNotFound
	}
	work := clone(got)
	write, err := fn(work)
	if err != nil || !write {
		return err
	}
	r.factors[id] = work
	return nil
}

// GetLive satisfies [mfa.Repository].
func (r *FakeRepository) GetLive(_ context.Context, personID string) (*mfa.Factor, error) {
	for _, f := range r.factors {
		if f.PersonID() == personID && !f.IsRevoked() {
			return clone(f), nil
		}
	}
	return nil, mfa.ErrFactorNotFound
}

// GetForChallenge satisfies [mfa.Repository].
func (r *FakeRepository) GetForChallenge(_ context.Context, personID, challengeID string) (*mfa.Factor, error) {
	for _, f := range r.factors {
		if f.PersonID() == personID && !f.IsRevoked() && challengeID != "" && f.EnrolmentChallengeID() == challengeID {
			return clone(f), nil
		}
	}
	return nil, mfa.ErrFactorNotFound
}

// clone copies a factor through its stored shape, as a database round trip would.
func clone(f *mfa.Factor) *mfa.Factor {
	step, used := f.LastUsedStep()
	var codes []mfa.RecoveryCode
	for _, c := range f.RecoveryCodes() {
		if c.IsLive() {
			codes = append(codes, mfa.UnmarshalRecoveryCodeFromDB(c.KeyID(), c.HMAC(), c.CreatedAt(), c.UsedAt(), c.RevokedAt()))
		}
	}
	return mfa.UnmarshalFactorFromDB(f.ID(), f.PersonID(), f.EnrolmentChallengeID(), f.Secret(), f.CreatedAt(), f.ConfirmedAt(),
		step, used, f.RevokedAt(), f.RevokeReason(), f.RevokedBy(), codes)
}

// FakeBox is an [mfa.SecretBox] over named keys, the first in front. Seal does not encrypt (the fake
// keeps the plain bytes); MAC and MACAll are real HMAC-SHA256 under each key's name.
type FakeBox struct {
	keyIDs []string
}

// NewFakeBox is a box over keyIDs, the first sealing and MACing.
func NewFakeBox(keyIDs ...string) *FakeBox { return &FakeBox{keyIDs: keyIDs} }

var _ mfa.SecretBox = (*FakeBox)(nil)

// Seal satisfies [mfa.SecretBox].
func (b *FakeBox) Seal(plain []byte) (string, []byte, error) {
	return b.keyIDs[0], append([]byte(nil), plain...), nil
}

// Open satisfies [mfa.SecretBox].
func (b *FakeBox) Open(_ string, ct []byte) ([]byte, error) { return append([]byte(nil), ct...), nil }

// MAC satisfies [mfa.SecretBox].
func (b *FakeBox) MAC(plain []byte) (string, []byte) { return b.keyIDs[0], sum(b.keyIDs[0], plain) }

// MACAll satisfies [mfa.SecretBox].
func (b *FakeBox) MACAll(plain []byte) map[string][]byte {
	out := make(map[string][]byte, len(b.keyIDs))
	for _, id := range b.keyIDs {
		out[id] = sum(id, plain)
	}
	return out
}

func sum(key string, plain []byte) []byte {
	m := hmac.New(sha256.New, []byte(key))
	m.Write(plain)
	return m.Sum(nil)
}
