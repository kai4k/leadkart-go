//go:build integration

// arch-test:no-timeout-needed — uses the per-test clone database; pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres and row locks; the counts read the clock they are given.

package adapters_test

import (
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// countedPerson is a person whose budget row exists, as it does before any code is registered: every route
// that takes a code spends the budget first.
func countedPerson(t *testing.T) string {
	t.Helper()
	person := mfaPerson(t)
	spendOnce(t, person)
	return person
}

func spendOnce(t *testing.T, person string) {
	t.Helper()
	pool := repoFixture(t)
	if ok, _, err := adapters.NewMfaAttemptBudgetPG(pool, pg.NewTransactor(pool), adapters.MfaAttemptLimit{PerMinute: 6, Burst: 10}).Spend(t.Context(), person, mfaNow); err != nil || !ok {
		t.Fatalf("spend: %v, %v", ok, err)
	}
}

func newCodeCounts(t *testing.T) *adapters.MfaCodeCountsPG {
	t.Helper()
	pool := repoFixture(t)
	return adapters.NewMfaCodeCountsPG(pool, pg.NewTransactor(pool))
}

// SQL-contract: the atomic MFA code counter, its row lock and its refusal without a row.
//
// TestMfaCodeCounts shares one database between its cases, which run one at a time and seed what they read.
func TestMfaCodeCounts(t *testing.T) {
	t.Parallel()
	repoFixture(t) // holds the database from the first case to the last
	// SQL-contract: the statements and the domain's rule ([mfa.CodeCount]) agree step by step (round 4).
	t.Run("HonoursTheContract", func(t *testing.T) { // arch-test:serial shares the parent's database
		t.Run("code counts contract", func(t *testing.T) { // arch-test:serial — one contract; its cases share one database
			identitytest.MfaCodeCountsContract(t, newCodeCounts(t), countedPerson)
		})
	})
	// SQL-contract: a person with no row has nothing counted and no lock, and a code of theirs cannot be
	// registered: the attempt fails rather than run uncounted.
	t.Run("ACodeThatCannotBeCountedIsRefused", func(t *testing.T) { // arch-test:serial shares the parent's database
		counts, person := newCodeCounts(t), mfaPerson(t)
		if got, err := counts.Get(t.Context(), person); err != nil || got != (mfa.CodeCount{}) {
			t.Fatalf("no row: %+v (%v), want zero", got, err)
		}
		if got, err := counts.Register(t.Context(), person, mfa.StandardCodeLockPolicy(), mfaNow); err == nil || got.Counted {
			t.Fatalf("registered with no row: %+v (%v), want an error", got, err)
		}
	})
	// SQL-contract: sixty codes at once over two instances: exactly the ten guesses left are counted, each with
	// its own number, the tenth alone sets the lock, and everyone else is refused with that lock. The same again
	// once the lock is over: ten more, one lock of twice the time.
	t.Run("ParallelCodesNeverPassTheGuessesLeft", func(t *testing.T) { // arch-test:serial shares the parent's database
		counts := [2]*adapters.MfaCodeCountsPG{newCodeCounts(t), newCodeCounts(t)}
		person := countedPerson(t)
		const codes = 60
		now := mfaNow
		for round, wantLock := range []time.Duration{15 * time.Minute, 30 * time.Minute} {
			var (
				wg    sync.WaitGroup
				start = make(chan struct{})
				got   [codes]mfa.CodeAttempt
				errs  [codes]error
			)
			for i := range codes {
				wg.Go(func() {
					<-start
					got[i], errs[i] = counts[i%2].Register(t.Context(), person, mfa.StandardCodeLockPolicy(), now)
				})
			}
			close(start)
			wg.Wait()
			numbers := map[int]bool{}
			locks := 0
			until := now.Add(wantLock)
			for i, a := range got {
				switch {
				case errs[i] != nil:
					t.Fatalf("round %d code %d: %v", round+1, i, errs[i])
				case a.Counted:
					numbers[a.Failed] = true
					if a.LocksCodes() {
						locks++
					}
				case !a.LockedUntil.Equal(until):
					t.Fatalf("round %d: a refused code says the lock until %v, want %v", round+1, a.LockedUntil, until)
				}
			}
			if len(numbers) != mfa.CodesPerLock || locks != 1 || !numbers[(round+1)*mfa.CodesPerLock] {
				t.Fatalf("round %d: counted %v with %d locks, want ten different numbers and one lock", round+1, numbers, locks)
			}
			if c, err := counts[0].Get(t.Context(), person); err != nil || c.Failed != (round+1)*mfa.CodesPerLock || !c.LockedUntil.Equal(until) {
				t.Fatalf("round %d: stored %+v (%v), want %d until %v", round+1, c, err, (round+1)*mfa.CodesPerLock, until)
			}
			now = until
		}
	})
	// SQL-contract: round 3, M-F, over the whole [command.MfaResetHandler] and the real guard cache. The logins have no evictor
	// here, so only the factor's liveness hook can drop the cached guard: the next request of the person whose
	// factor was reset must not read "holds a second factor" from the cache. The same reset takes the count of
	// wrong codes and their lock back to zero (round 4).
	t.Run("EvictsTheGuardAndEndsTheCodeLock", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		r := newMfaRig(t)
		logins, m := seedLogin(t, "reset-"+ids.NewV7().String()+"@example.test")
		who := m.PersonID()
		if err := r.repo.Add(t.Context(), r.confirmed(t, who.String())); err != nil {
			t.Fatal(err)
		}

		hybrid := newHybridFixture(t, who, testStamp1).cache
		guards := adapters.NewSecurityStampCache(hybrid, logins)
		factors := mfa.WithLivenessHook(r.repo, adapters.GuardEvictionHook(guards))
		counts := newCodeCounts(t)
		spendOnce(t, who.String())
		for range mfa.CodesPerLock {
			if _, err := counts.Register(t.Context(), who.String(), mfa.StandardCodeLockPolicy(), mfaNow); err != nil {
				t.Fatal(err)
			}
		}
		if c, err := counts.Get(t.Context(), who.String()); err != nil || !c.LockedAt(mfaNow) {
			t.Fatalf("before the reset: %+v (%v), want a standing lock", c, err)
		}
		if g, err := guards.Get(t.Context(), who); err != nil || !g.SecondFactor {
			t.Fatalf("before the reset the cached guard says %+v (%v), want a second factor held", g, err)
		}

		memberships, persons := adapters.NewMembershipRepository(pool, tx), adapters.NewPersonRepository(pool, tx)
		clock := func() time.Time { return mfaNow }
		guard := command.NewPersonChangeGuard(tx, adapters.NewAuthorityLockPG(), memberships, adapters.NewRoleRepository(pool, tx), persons, logins, testNewStamp, clock)
		reset := command.NewMfaResetHandler(guard, memberships, logins, adapters.NewRefreshTokenFamilyRepository(pool, tx), factors, counts, adapters.NewOutboxEnqueuer(), clock, testNewStamp)
		operator, err := authority.NewActor(authority.ActorInput{
			MembershipID: "0190a000-0000-7000-8000-0000000000a1", TenantID: "0190a000-0000-7000-8000-0000000000a2",
			OperatorPersonID: "0190a000-0000-7000-8000-0000000000a3", IsSuperUser: true, IsPlatformOperator: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := reset.Handle(t.Context(), command.MfaResetCommand{PersonID: who, Reason: "lost phone, ticket 4412", Actor: operator}); err != nil {
			t.Fatalf("reset: %v", err)
		}

		if g, err := guards.Get(t.Context(), who); err != nil || g.SecondFactor {
			t.Fatalf("after the reset the cached guard says %+v (%v), want no second factor", g, err)
		}
		if c, err := counts.Get(t.Context(), who.String()); err != nil || c != (mfa.CodeCount{}) {
			t.Fatalf("after the reset: %+v (%v), want no count and no lock", c, err)
		}
	})
}
