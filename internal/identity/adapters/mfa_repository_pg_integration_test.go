//go:build integration

// arch-test:no-timeout-needed — uses the shared pgtest container (per-package); pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres and row locks; the factor reads the clock it is given.
//
// arch-test:raw-sql-justified — the at-rest check reads the stored ciphertext straight from the table:
//   no adapter ever returns it, which is the point.

package adapters_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

var mfaNow = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

type mfaRig struct {
	repo *adapters.MfaRepositoryPG
	box  *adapters.MfaSecretBox
}

func newMfaRig(t *testing.T) mfaRig {
	t.Helper()
	pool := repoFixture(t)
	box := mfaBox(t, mfaKey(t, "k1", 7))
	return mfaRig{repo: adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool), box), box: box}
}

func (r mfaRig) enrol(t *testing.T, personID string) *mfa.Factor {
	t.Helper()
	f, err := mfa.NewFactor(ids.NewV7().String(), personID, "jti-"+ids.NewV7().String(), []byte("twenty byte secret!!"), mfaNow)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func mfaPerson(t *testing.T) string {
	t.Helper()
	pool := repoFixture(t)
	p := newPerson(t, ids.NewV7().String()+"@mfa.test")
	if err := adapters.NewPersonRepository(pool, pg.NewTransactor(pool)).Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p.ID().String()
}

// SQL-contract: uq_mfa_factors_live_person holds one live factor per person; a revoked one frees the
// slot and stays; the live factor reads back with its challenge and its secret opened.
func TestMfaRepositoryPG_OneLiveFactorPerPerson(t *testing.T) {
	r := newMfaRig(t)
	person := mfaPerson(t)
	first := r.enrol(t, person)
	if err := r.repo.Add(t.Context(), first); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := r.repo.Add(t.Context(), r.enrol(t, person)); !errors.Is(err, mfa.ErrLiveFactorExists) {
		t.Fatalf("a second live factor: %v, want ErrLiveFactorExists", err)
	}
	got, err := r.repo.GetForChallenge(t.Context(), person, first.EnrolmentChallengeID())
	if err != nil || got.ID() != first.ID() || !bytes.Equal(got.Secret(), first.Secret()) {
		t.Fatalf("GetForChallenge = %v, %v; want the first factor with its secret", got, err)
	}
	if _, err := r.repo.GetForChallenge(t.Context(), person, "another challenge"); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("another challenge: %v, want ErrFactorNotFound", err)
	}
	if err := r.repo.UpdateByID(t.Context(), first.ID(), func(f *mfa.Factor) (bool, error) {
		return true, f.Revoke("lost the phone", person, mfaNow)
	}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := r.repo.GetLive(t.Context(), person); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("GetLive after the revocation: %v, want ErrFactorNotFound", err)
	}
	second := r.enrol(t, person)
	if err := r.repo.Add(t.Context(), second); err != nil {
		t.Fatalf("a new factor after the revocation: %v", err)
	}
	if live, err := r.repo.GetLive(t.Context(), person); err != nil || live.ID() != second.ID() {
		t.Fatalf("GetLive = %v, %v; want the second factor", live, err)
	}
	if err := r.repo.UpdateByID(t.Context(), ids.NewV7().String(), func(*mfa.Factor) (bool, error) { return true, nil }); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("UpdateByID of a missing factor: %v, want ErrFactorNotFound", err)
	}

	var stored []byte
	if err := repoFixture(t).QueryRow(t.Context(), `SELECT secret_ciphertext FROM identity.mfa_factors WHERE id = $1`, second.ID()).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, second.Secret()) {
		t.Fatal("the TOTP secret is stored in plain")
	}
}

// SQL-contract: a recovery code is spent once under the factor's row lock: of two concurrent uses one
// wins; the confirmation's step is kept, so the same code is refused after a reload.
func TestMfaRepositoryPG_RecoveryCodeUsedOnce(t *testing.T) {
	r := newMfaRig(t)
	person := mfaPerson(t)
	f := r.enrol(t, person)
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, r.box)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ReplaceRecoveryCodes(keyID, hashed, mfaNow); err != nil {
		t.Fatal(err)
	}
	if err := r.repo.Add(t.Context(), f); err != nil {
		t.Fatalf("Add: %v", err)
	}

	var wg sync.WaitGroup
	used := make([]bool, 2)
	errs := make([]error, 2)
	for i := range used {
		wg.Go(func() {
			errs[i] = r.repo.UpdateByID(t.Context(), f.ID(), func(f *mfa.Factor) (bool, error) {
				used[i] = f.UseRecoveryCode(mfa.RecoveryCandidates(plain[2], r.box), mfaNow)
				return used[i], nil
			})
		})
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || used[0] == used[1] {
		t.Fatalf("two concurrent uses: used %v, errors %v; want exactly one", used, errs)
	}
	live, err := r.repo.GetLive(t.Context(), person)
	if err != nil || live.RecoveryCodesLeft() != mfa.RecoveryCodeCount-1 {
		t.Fatalf("after one use: %v codes left, %v; want %d", live.RecoveryCodesLeft(), err, mfa.RecoveryCodeCount-1)
	}

	_, keyID2, hashed2, err := mfa.NewRecoveryCodes(rand.Reader, r.box)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.repo.UpdateByID(t.Context(), f.ID(), func(f *mfa.Factor) (bool, error) {
		return true, f.ReplaceRecoveryCodes(keyID2, hashed2, mfaNow.Add(time.Minute))
	}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	live, err = r.repo.GetLive(t.Context(), person)
	if err != nil || live.RecoveryCodesLeft() != mfa.RecoveryCodeCount || live.UseRecoveryCode(mfa.RecoveryCandidates(plain[3], r.box), mfaNow) {
		t.Fatalf("after the replacement the old set still works or the new one is missing (%v)", err)
	}
}
