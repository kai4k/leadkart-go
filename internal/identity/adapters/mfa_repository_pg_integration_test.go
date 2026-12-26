//go:build integration

// arch-test:no-timeout-needed — uses the per-test clone database; pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres and row locks; the factor reads the clock it is given.

package adapters_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	domainperson "github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

var mfaNow = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

var mfaTestSecret = []byte("twenty byte secret!!")

type mfaRig struct {
	repo *adapters.MfaRepositoryPG
	box  *adapters.MfaSecretBox
}

func newMfaRig(t *testing.T) mfaRig {
	t.Helper()
	pool := repoFixture(t)
	return mfaRig{repo: adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool)), box: mfaBox(t, mfaKey(t, "k1", 7))}
}

// enrol is a pending factor of a sign-in challenge (not yet stored).
func (r mfaRig) enrol(t *testing.T, personID string) *mfa.Factor {
	t.Helper()
	f, err := mfa.NewFactor(mfa.ID(ids.NewV7().String()), personID, "jti-"+ids.NewV7().String(), mfaTestSecret, r.box, mfaNow)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// confirmed is a factor confirmed with the code of mfaNow (not yet stored).
func (r mfaRig) confirmed(t *testing.T, personID string) *mfa.Factor {
	t.Helper()
	f := r.enrol(t, personID)
	if err := f.Confirm(mfaCodeAt(t, mfaNow), r.box, mfaNow); err != nil {
		t.Fatal(err)
	}
	return f
}

func mfaCodeAt(t *testing.T, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(mfa.EncodeSecret(mfaTestSecret), at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	return code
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

// SQL-contract: MFA unique indexes, replay and attempt budget statements, row locks.
//
// TestMfaRepositoryPG shares one database between its cases, which run one at a time and seed what they read.
func TestMfaRepositoryPG(t *testing.T) {
	t.Parallel()
	repoFixture(t) // holds the database from the first case to the last
	// SQL-contract: a person holds at most one pending and one live factor (uq_mfa_factors_pending_person,
	// uq_mfa_factors_live_person, review sec2 I-1): a pending enrolment never reads as live, and the live
	// one stays live beside it until the confirmation; a revoked one frees its slot and stays.
	t.Run("OnePendingAndOneLiveFactorPerPerson", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newMfaRig(t)
		person := mfaPerson(t)
		held := r.confirmed(t, person)
		if err := r.repo.Add(t.Context(), held); err != nil {
			t.Fatalf("Add live: %v", err)
		}
		if err := r.repo.Add(t.Context(), r.confirmed(t, person)); !errors.Is(err, mfa.ErrLiveFactorExists) {
			t.Fatalf("a second live factor: %v, want ErrLiveFactorExists", err)
		}
		pending := r.enrol(t, person)
		if err := r.repo.Add(t.Context(), pending); err != nil {
			t.Fatalf("Add pending beside the live one: %v", err)
		}
		if err := r.repo.Add(t.Context(), r.enrol(t, person)); !errors.Is(err, mfa.ErrPendingFactorExists) {
			t.Fatalf("a second pending factor: %v, want ErrPendingFactorExists", err)
		}
		if live, err := r.repo.GetLive(t.Context(), person); err != nil || live.ID() != held.ID() {
			t.Fatalf("GetLive = %v, %v; want the held factor, never the pending one", live, err)
		}
		got, err := r.repo.GetForChallenge(t.Context(), person, pending.EnrolmentChallengeID())
		if err != nil || got.ID() != pending.ID() {
			t.Fatalf("GetForChallenge = %v, %v; want the pending factor", got, err)
		}
		if opened, err := got.OpenSecret(r.box); err != nil || !bytes.Equal(opened, mfaTestSecret) {
			t.Fatalf("the reloaded secret opens to %q, %v", opened, err)
		}
		if _, err := r.repo.GetForChallenge(t.Context(), person, held.EnrolmentChallengeID()); !errors.Is(err, mfa.ErrFactorNotFound) {
			t.Fatalf("a confirmed factor by its challenge: %v, want ErrFactorNotFound", err)
		}
		if err := r.repo.UpdateByID(t.Context(), held.ID(), func(f *mfa.Factor) (bool, error) {
			return true, f.Revoke("lost the phone", person, mfaNow)
		}); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		if _, err := r.repo.GetLive(t.Context(), person); !errors.Is(err, mfa.ErrFactorNotFound) {
			t.Fatalf("GetLive after the revocation: %v, want ErrFactorNotFound", err)
		}
		if err := r.repo.UpdateByID(t.Context(), pending.ID(), func(f *mfa.Factor) (bool, error) {
			return true, f.Confirm(mfaCodeAt(t, mfaNow.Add(time.Minute)), r.box, mfaNow.Add(time.Minute))
		}); err != nil {
			t.Fatalf("confirm the pending one: %v", err)
		}
		if live, err := r.repo.GetLive(t.Context(), person); err != nil || live.ID() != pending.ID() {
			t.Fatalf("GetLive = %v, %v; want the newly confirmed factor", live, err)
		}
		if err := r.repo.UpdateByID(t.Context(), mfa.ID(ids.NewV7().String()), func(*mfa.Factor) (bool, error) { return true, nil }); !errors.Is(err, mfa.ErrFactorNotFound) {
			t.Fatalf("UpdateByID of a missing factor: %v, want ErrFactorNotFound", err)
		}

		row, err := db.New(repoFixture(t)).GetMfaFactorForUpdate(t.Context(), pgconv.PgUUID(uuid.MustParse(string(pending.ID()))))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(row.SecretCiphertext, mfaTestSecret) {
			t.Fatal("the TOTP secret is stored in plain")
		}
	})
	// SQL-contract: a TOTP step is spent once across reloads and repository instances (review sec1,
	// persisted replay): the confirmation's step is refused after a reload, and of two instances
	// verifying the next step at once exactly one wins.
	t.Run("TotpStepSpentOnceAcrossInstances", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newMfaRig(t)
		other := adapters.NewMfaRepositoryPG(repoFixture(t), pg.NewTransactor(repoFixture(t)))
		person := mfaPerson(t)
		f := r.confirmed(t, person)
		if err := r.repo.Add(t.Context(), f); err != nil {
			t.Fatalf("Add: %v", err)
		}
		replay := mfaCodeAt(t, mfaNow)
		if err := other.UpdateByID(t.Context(), f.ID(), func(f *mfa.Factor) (bool, error) {
			return true, f.Verify(replay, r.box, mfaNow.Add(5*time.Second))
		}); !errors.Is(err, mfa.ErrCodeInvalid) {
			t.Fatalf("the confirmation's code again on another instance: %v, want refused", err)
		}
		next := mfaNow.Add(30 * time.Second)
		code := mfaCodeAt(t, next)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, repo := range []*adapters.MfaRepositoryPG{r.repo, other} {
			wg.Go(func() {
				errs[i] = repo.UpdateByID(t.Context(), f.ID(), func(f *mfa.Factor) (bool, error) {
					return true, f.Verify(code, r.box, next)
				})
			})
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("two instances verifying one step: %v; want exactly one accepted", errs)
		}
	})
	// SQL-contract: a sign-in challenge's code attempts and its single use live on its row
	// (identity.mfa_challenges, review sec2 M-1), shared by every instance.
	t.Run("CountsAndSpendsOnceAcrossInstances", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		a, b := adapters.NewMfaChallengeStrikesPG(pool, pg.NewTransactor(pool)), adapters.NewMfaChallengeStrikesPG(pool, pg.NewTransactor(pool))
		person, jti := mfaPerson(t), "jti-"+ids.NewV7().String()
		exp := mfaNow.Add(5 * time.Minute)
		for i, s := range []*adapters.MfaChallengeStrikesPG{a, b, a} {
			n, spent, err := s.Strike(t.Context(), jti, person, exp)
			if err != nil || spent || n != i+1 {
				t.Fatalf("strike %d = %d, %v, %v; want %d, unspent", i+1, n, spent, err, i+1)
			}
		}
		oks := make([]bool, 2)
		var wg sync.WaitGroup
		for i, s := range []*adapters.MfaChallengeStrikesPG{a, b} {
			wg.Go(func() {
				var err error
				oks[i], err = s.Spend(t.Context(), jti, mfaNow)
				if err != nil {
					t.Errorf("spend: %v", err)
				}
			})
		}
		wg.Wait()
		if oks[0] == oks[1] {
			t.Fatalf("two spends of one challenge: %v; want exactly one", oks)
		}
		if _, spent, err := b.Strike(t.Context(), jti, person, exp); err != nil || !spent {
			t.Fatalf("a strike after the spend: spent %v, %v; want spent", spent, err)
		}
	})
	// SQL-contract: the per-person budget of the MFA routes (RateLimit.Mfa) lives on the person's row
	// (identity.mfa_attempt_budgets, round 2 item 2): two instances (two replicas) spend one budget, so a
	// burst of 3 is 3 in all, never 3 per instance; the refusal says the wait, and the budget refills at
	// its rate. Concurrent spends past the burst never overspend it.
	t.Run("TwoInstancesShareOneBudget", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		limit := adapters.MfaAttemptLimit{PerMinute: 6, Burst: 3} // one attempt per 10 s, three at once
		a, b := adapters.NewMfaAttemptBudgetPG(pool, pg.NewTransactor(pool), limit), adapters.NewMfaAttemptBudgetPG(pool, pg.NewTransactor(pool), limit)
		person := mfaPerson(t)
		for i, s := range []*adapters.MfaAttemptBudgetPG{a, b, a} {
			if ok, _, err := s.Spend(t.Context(), person, mfaNow); err != nil || !ok {
				t.Fatalf("spend %d = %v, %v; want allowed (burst 3)", i+1, ok, err)
			}
		}
		ok, wait, err := b.Spend(t.Context(), person, mfaNow)
		if err != nil || ok {
			t.Fatalf("the fourth spend on the other instance = %v, %v; want refused", ok, err)
		}
		if wait != 10*time.Second {
			t.Fatalf("the wait = %v, want 10s (one attempt per 10 s)", wait)
		}
		if ok, _, err := a.Spend(t.Context(), mfaPerson(t), mfaNow); err != nil || !ok {
			t.Fatalf("another person's spend = %v, %v; want allowed (one budget per person)", ok, err)
		}
		if ok, _, err := a.Spend(t.Context(), person, mfaNow.Add(10*time.Second)); err != nil || !ok {
			t.Fatalf("a spend 10 s later = %v, %v; want allowed (refilled one)", ok, err)
		}

		racer := mfaPerson(t)
		var allowed atomic.Int32
		var wg sync.WaitGroup
		for i := range 8 {
			s := []*adapters.MfaAttemptBudgetPG{a, b}[i%2]
			wg.Go(func() {
				ok, _, err := s.Spend(t.Context(), racer, mfaNow)
				if err != nil {
					t.Errorf("concurrent spend: %v", err)
				}
				if ok {
					allowed.Add(1)
				}
			})
		}
		wg.Wait()
		if n := allowed.Load(); n != 3 {
			t.Fatalf("8 concurrent spends on two instances allowed %d, want 3 (the burst, once)", n)
		}
	})
	// SQL-contract: the session guard every request reads says, in the same statement (round 2 item 3),
	// whether the person holds a live factor: a pending one is not, a confirmed one is, a revoked one is no
	// longer.
	t.Run("SessionGuardSaysWhetherALiveFactorIsHeld", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newMfaRig(t)
		pool := repoFixture(t)
		logins := adapters.NewLoginRepository(pool, pg.NewTransactor(pool))
		person := mfaPerson(t)
		held := func(when string, want bool) {
			t.Helper()
			g, err := logins.GetSessionGuard(t.Context(), domainperson.ID(person))
			if err != nil || g.SecondFactor != want {
				t.Fatalf("%s: second factor %v (%v), want %v", when, g.SecondFactor, err, want)
			}
		}
		held("no factor", false)
		pending := r.enrol(t, person)
		if err := r.repo.Add(t.Context(), pending); err != nil {
			t.Fatal(err)
		}
		held("a pending factor", false)
		if err := r.repo.UpdateByID(t.Context(), pending.ID(), func(f *mfa.Factor) (bool, error) {
			return true, f.Confirm(mfaCodeAt(t, mfaNow), r.box, mfaNow)
		}); err != nil {
			t.Fatal(err)
		}
		held("a confirmed factor", true)
		if err := r.repo.UpdateByID(t.Context(), pending.ID(), func(f *mfa.Factor) (bool, error) {
			return true, f.Revoke("reset by support", person, mfaNow)
		}); err != nil {
			t.Fatal(err)
		}
		held("a revoked factor", false)
	})
	// SQL-contract: a recovery code is spent once under the factor's row lock: of two concurrent uses one
	// wins; the confirmation's step is kept, so the same code is refused after a reload.
	t.Run("RecoveryCodeUsedOnce", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newMfaRig(t)
		person := mfaPerson(t)
		f := r.confirmed(t, person)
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
	})
	// SQL-contract: the statements honour the repository contract the test fake does (review sec1 M10,
	// round 2 item 4): the partial unique indexes keep one live and one pending factor per person, the row
	// lock serialises two updates of one factor (pinned here alone: TestMfaRepositoryPG_RecoveryCodeUsedOnce),
	// only live codes load, a spent step stays spent.
	t.Run("HonoursTheRepositoryContract", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		box := mfaBox(t, mfaKey(t, "k1", 7))
		t.Run("repository contract", func(t *testing.T) { // arch-test:serial — one repository contract; its cases share one database
			identitytest.MfaRepositoryContract(t, box, func() mfa.Repository { return adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool)) }, mfaPerson)
		})
	})
}
