// Package mfatest provides the in-memory FakeRepository implementing [mfa.Repository] and a FakeBox
// implementing [mfa.SecretBox] (ADR 0062: a faithful fake, one per test). The fake and the Postgres
// repository answer the same contract (identitytest.MfaRepositoryContract).
package mfatest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// FakeRepository honours the contract: one live (confirmed, unrevoked) and one pending (unconfirmed,
// unrevoked) factor per person; UpdateByID stores what fn changed only when it answers true. Single owner
// (TDL canon): no lock, so concurrency is pinned on Postgres alone (identitytest.MfaRepositoryContract).
type FakeRepository struct {
	factors map[string]*mfa.Factor
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{factors: map[string]*mfa.Factor{}} }

var _ mfa.Repository = (*FakeRepository)(nil)

// Add satisfies [mfa.Repository].
func (r *FakeRepository) Add(_ context.Context, f *mfa.Factor) error {
	if err := r.slotTaken(f, ""); err != nil {
		return err
	}
	r.factors[f.ID()] = clone(f)
	return nil
}

// slotTaken is the partial unique indexes: another factor of the person in the same live or pending slot.
func (r *FakeRepository) slotTaken(f *mfa.Factor, self string) error {
	for id, got := range r.factors {
		if id == self || got.PersonID() != f.PersonID() {
			continue
		}
		switch {
		case f.IsLive() && got.IsLive():
			return mfa.ErrLiveFactorExists
		case f.IsPending() && got.IsPending():
			return mfa.ErrPendingFactorExists
		}
	}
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
	if err := r.slotTaken(work, id); err != nil {
		return err
	}
	r.factors[id] = work
	return nil
}

// GetLive satisfies [mfa.Repository].
func (r *FakeRepository) GetLive(_ context.Context, personID string) (*mfa.Factor, error) {
	return r.first(func(f *mfa.Factor) bool { return f.PersonID() == personID && f.IsLive() })
}

// GetPending satisfies [mfa.Repository].
func (r *FakeRepository) GetPending(_ context.Context, personID string) (*mfa.Factor, error) {
	return r.first(func(f *mfa.Factor) bool { return f.PersonID() == personID && f.IsPending() })
}

// GetForChallenge satisfies [mfa.Repository].
func (r *FakeRepository) GetForChallenge(_ context.Context, personID, challengeID string) (*mfa.Factor, error) {
	return r.first(func(f *mfa.Factor) bool {
		return f.PersonID() == personID && f.IsPending() && challengeID != "" && f.EnrolmentChallengeID() == challengeID
	})
}

func (r *FakeRepository) first(match func(*mfa.Factor) bool) (*mfa.Factor, error) {
	for _, f := range r.factors {
		if match(f) {
			return clone(f), nil
		}
	}
	return nil, mfa.ErrFactorNotFound
}

// clone copies a factor through its stored shape, as a database round trip would (only live codes
// load).
func clone(f *mfa.Factor) *mfa.Factor {
	step, used := f.LastUsedStep()
	keyID, sealed := f.SealedSecret()
	var codes []mfa.RecoveryCode
	for _, c := range f.RecoveryCodes() {
		if c.IsLive() {
			codes = append(codes, mfa.UnmarshalRecoveryCodeFromDB(c.KeyID(), c.HMAC(), c.CreatedAt(), c.UsedAt(), c.RevokedAt()))
		}
	}
	return mfa.UnmarshalFactorFromDB(mfa.FactorRecord{
		ID: f.ID(), PersonID: f.PersonID(), EnrolmentChallengeID: f.EnrolmentChallengeID(), KeyID: keyID, SealedSecret: sealed,
		CreatedAt: f.CreatedAt(), ConfirmedAt: f.ConfirmedAt(), LastUsedStep: step, StepUsed: used, RevokedAt: f.RevokedAt(),
		RevokeReason: f.RevokeReason(), RevokedBy: f.RevokedBy(), CodeLockStreak: f.CodeLockStreak(), Codes: codes,
	})
}

// FakeBox is an [mfa.SecretBox] over named keys, the first in front. Seal is a keyed XOR with a tag
// (not encryption, but it honours the contract: the key id and the aad must match to open, an
// unconfigured key never opens, and the ciphertext does not carry the plain bytes); MAC and MACAll
// are real HMAC-SHA256 under each key's name.
type FakeBox struct {
	keyIDs []string
}

// NewFakeBox is a box over keyIDs, the first sealing and MACing.
func NewFakeBox(keyIDs ...string) *FakeBox { return &FakeBox{keyIDs: keyIDs} }

var _ mfa.SecretBox = (*FakeBox)(nil)

// fakeTagSize is the length of the fake's binding tag.
const fakeTagSize = 8

// Seal satisfies [mfa.SecretBox].
func (b *FakeBox) Seal(plain, aad []byte) (string, []byte, error) {
	id := b.keyIDs[0]
	pad := sum(id, append([]byte("pad|"), aad...))
	out := append([]byte(nil), sum(id, append([]byte("tag|"), aad...))[:fakeTagSize]...)
	for i, c := range plain {
		out = append(out, c^pad[i%len(pad)])
	}
	return id, out, nil
}

// Open satisfies [mfa.SecretBox].
func (b *FakeBox) Open(keyID string, ct, aad []byte) ([]byte, error) {
	if !slices.Contains(b.keyIDs, keyID) || len(ct) < fakeTagSize ||
		!hmac.Equal(ct[:fakeTagSize], sum(keyID, append([]byte("tag|"), aad...))[:fakeTagSize]) {
		return nil, errors.New("mfatest: does not open")
	}
	pad := sum(keyID, append([]byte("pad|"), aad...))
	out := make([]byte, 0, len(ct)-fakeTagSize)
	for i, c := range ct[fakeTagSize:] {
		out = append(out, c^pad[i%len(pad)])
	}
	return out, nil
}

// FrontKeyID satisfies [mfa.SecretBox].
func (b *FakeBox) FrontKeyID() string { return b.keyIDs[0] }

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
