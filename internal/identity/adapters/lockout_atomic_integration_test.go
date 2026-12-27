//go:build integration

// arch-test:no-timeout-needed — shares the package's pgtest container; execution
//   is bounded by the pgxpool conn timeouts and the package-level test timeout.
//
// SQL-CONTRACT COVERAGE (ADR 0062): the atomic failed-login statements of
// identity.membership_logins (RegisterLoginFailedLogins, the lockout is per login since
// the ADR 0079 amendment fix round 1) and identity.login_phantom_failures
// (RegisterPhantomLoginFailure) behave exactly like the aggregate's own policy
// (login.RegisterFailedLogin), serialise concurrent attempts on the row, count each
// login of one attempt on its own row, and the phantom table holds no address.

package adapters_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

var lockoutBase = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// lockoutSequences are attempt times (offsets from lockoutBase). They cover: the
// threshold inside one window, a window that elapses mid-run, a lock that expires,
// attempts while locked, and the boundary where a failure is exactly one window old.
func lockoutSequences() map[string][]time.Duration {
	secs := func(n int, step time.Duration) []time.Duration {
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = time.Duration(i) * step
		}
		return out
	}
	return map[string][]time.Duration{
		"nine then a tenth in one window":     secs(10, time.Second),
		"attempts while locked keep the lock": secs(14, time.Second),
		"window elapses before the threshold": append(secs(9, time.Second), 9*time.Second+person.LockoutWindow+time.Second, 9*time.Second+person.LockoutWindow+2*time.Second),
		"exactly one window old is not elapsed": append(secs(9, time.Second),
			8*time.Second+person.LockoutWindow, 8*time.Second+person.LockoutWindow+time.Second),
		"lock expires then a fresh run": append(secs(10, time.Second),
			10*time.Second+person.LockoutDuration+person.LockoutWindow+time.Minute,
			10*time.Second+person.LockoutDuration+person.LockoutWindow+time.Minute+time.Second),
		"lock expires inside the window of the last failure": append(secs(10, time.Second),
			9*time.Second+person.LockoutDuration+time.Second, 9*time.Second+person.LockoutDuration+2*time.Second),
		"a single attempt": secs(1, time.Second),
	}
}

// step is what one attempt produced, comparable across implementations.
type step struct {
	count      int
	locked     time.Time
	justLocked bool
}

func aggregateRun(t *testing.T, offsets []time.Duration) []step {
	t.Helper()
	l, err := login.New(login.Owner{
		MembershipID: memberid.ID(ids.NewV7().String()), PersonID: person.ID(ids.NewV7().String()), TenantID: newTenant(t).ID(),
	}, person.NewSecurityStamp(ids.NewV7()))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]step, 0, len(offsets))
	for _, off := range offsets {
		now := lockoutBase.Add(off)
		was := l.IsLocked(now)
		l.RegisterFailedLogin(now)
		out = append(out, step{l.FailedLoginCount(), l.LockedUntil(), !was && l.IsLocked(now)})
	}
	return out
}

// seedLogin is a fresh membership whose login holds a password, and the repository.
func seedLogin(t *testing.T, addr string) (*adapters.LoginRepository, *membership.Membership) {
	t.Helper()
	logins, m := seedLoginOwner(t, addr)
	hash, err := person.NewPasswordHash(strongHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hash, person.NewSecurityStamp(ids.NewV7()), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	return logins, m
}

// registerOne counts one failed attempt on m's login through the statement.
func registerOne(t *testing.T, logins *adapters.LoginRepository, m memberid.ID, now time.Time) (person.LockoutOutcome, error) {
	t.Helper()
	outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []memberid.ID{m}, login.StandardLockoutPolicy(), now)
	if err != nil {
		return person.LockoutOutcome{}, err
	}
	o, ok := outs[m]
	if !ok {
		t.Errorf("no outcome for login %s", m)
	}
	return o, nil
}

// TestLockoutStorage shares one database between its cases, which run one at a time and seed what they read.
func TestLockoutStorage(t *testing.T) {
	t.Parallel()
	repoFixture(t) // holds the database from the first case to the last
	// The purge deletes rows whose window AND lock have both passed, only those, and
	// no more than the batch size per call.
	t.Run("PurgeExpired_DeletesOnlyDeadRowsInBatches", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewPhantomLockoutRepository(pool, pg.NewTransactor(pool), []byte("phantom-purge-secret-0123456789a"))
		mk := func(name string) email.Address {
			a, _ := email.New(name + "@example.test")
			return a
		}
		now := lockoutBase.Add(time.Hour)
		old := mk("old-unlocked") // one failure long ago: dead
		oldA, oldB := mk("old-unlocked-2"), mk("old-unlocked-3")
		fresh := mk("fresh")        // one failure a minute ago: window still open
		lockedStill := mk("locked") // locked until after now: must stay
		for _, a := range []email.Address{old, oldA, oldB} {
			if _, err := repo.RegisterFailure(t.Context(), a, login.StandardLockoutPolicy(), now.Add(-person.LockoutWindow-time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := repo.RegisterFailure(t.Context(), fresh, login.StandardLockoutPolicy(), now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		for range person.MaxFailedLogins {
			if _, err := repo.RegisterFailure(t.Context(), lockedStill, login.StandardLockoutPolicy(), now.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		// An expired lock whose window also passed is dead too.
		expiredLock := mk("expired-lock")
		for range person.MaxFailedLogins {
			if _, err := repo.RegisterFailure(t.Context(), expiredLock, login.StandardLockoutPolicy(), now.Add(-person.LockoutDuration-person.LockoutWindow-time.Hour)); err != nil {
				t.Fatal(err)
			}
		}

		n, err := repo.PurgeExpired(t.Context(), now, 2)
		if err != nil || n != 2 {
			t.Fatalf("first purge deleted %d (err %v), want exactly the batch of 2", n, err)
		}
		n, err = repo.PurgeExpired(t.Context(), now, 100)
		if err != nil || n != 2 {
			t.Fatalf("second purge deleted %d (err %v), want the remaining 2 dead rows", n, err)
		}
		n, err = repo.PurgeExpired(t.Context(), now, 100)
		if err != nil || n != 0 {
			t.Fatalf("third purge deleted %d (err %v), want 0", n, err)
		}
		if out, err := repo.RegisterFailure(t.Context(), lockedStill, login.StandardLockoutPolicy(), now); err != nil || !out.LockedAt(now) {
			t.Fatalf("an active lock was purged: outcome=%+v err=%v", out, err)
		}
		if left := seedtest.PhantomRowCount(t.Context(), t, pool); left != 2 {
			t.Fatalf("%d rows left, want fresh + locked", left)
		}
	})
	// The phantom statement follows the same policy as well.
	t.Run("RegisterFailure_MatchesTheAggregatePolicy", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewPhantomLockoutRepository(pool, pg.NewTransactor(pool), []byte("phantom-parity-secret-0123456789"))
		for name, offsets := range lockoutSequences() {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				addr, err := email.New("phantom-" + ids.NewV7().String()[24:] + "@example.test")
				if err != nil {
					t.Fatal(err)
				}
				want := aggregateRun(t, offsets)
				for i, off := range offsets {
					out, err := repo.RegisterFailure(t.Context(), addr, login.StandardLockoutPolicy(), lockoutBase.Add(off))
					if err != nil {
						t.Fatalf("attempt %d: %v", i+1, err)
					}
					if out.FailedCount != want[i].count || !out.LockedUntil.Equal(want[i].locked) {
						t.Fatalf("attempt %d at +%v: statement count=%d locked=%v, aggregate count=%d locked=%v",
							i+1, off, out.FailedCount, out.LockedUntil, want[i].count, want[i].locked)
					}
				}
			})
		}
	})
	// Concurrent attempts on one row are serialised by the statement: counts 1..N each
	// seen exactly once (no lost update), the lock is crossed by exactly one attempt,
	// and everything after it reports the same lock.
	t.Run("ConcurrentAttemptsAreSerialisedOnTheRow", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		logins, m := seedLogin(t, "conc-"+ids.NewV7().String()[24:]+"@example.test")
		phantom := adapters.NewPhantomLockoutRepository(pool, pg.NewTransactor(pool), []byte("phantom-conc-secret-0123456789ab"))
		ghost, _ := email.New("ghost-" + ids.NewV7().String()[24:] + "@example.test")

		const n = 25
		for name, register := range map[string]func() (person.LockoutOutcome, error){
			"real": func() (person.LockoutOutcome, error) {
				return registerOne(t, logins, m.ID(), lockoutBase)
			},
			"phantom": func() (person.LockoutOutcome, error) {
				return phantom.RegisterFailure(t.Context(), ghost, login.StandardLockoutPolicy(), lockoutBase)
			},
		} {
			var (
				wg   sync.WaitGroup
				mu   sync.Mutex
				outs []person.LockoutOutcome
			)
			start := make(chan struct{})
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					o, err := register()
					if err != nil {
						t.Errorf("%s: %v", name, err)
						return
					}
					mu.Lock()
					outs = append(outs, o)
					mu.Unlock()
				}()
			}
			close(start)
			wg.Wait()
			seen := map[int]int{}
			locks := 0
			var until time.Time
			for _, o := range outs {
				seen[o.FailedCount]++
				if o.JustLocked {
					locks++
				}
				if o.LockedAt(lockoutBase) {
					if until.IsZero() {
						until = o.LockedUntil
					} else if !until.Equal(o.LockedUntil) {
						t.Errorf("%s: two different locks %v and %v", name, until, o.LockedUntil)
					}
				}
			}
			for c := 1; c <= n; c++ {
				if seen[c] != 1 {
					t.Errorf("%s: count %d seen %d times (a lost or duplicated update)", name, c, seen[c])
				}
			}
			if name == "real" && locks != 1 {
				t.Errorf("real: %d attempts reported crossing the threshold, want exactly 1", locks)
			}
			lockedAnswers := 0
			for _, o := range outs {
				if o.LockedAt(lockoutBase) {
					lockedAnswers++
				}
			}
			if want := n - person.MaxFailedLogins + 1; lockedAnswers != want {
				t.Errorf("%s: %d locked answers, want %d (the crossing attempt and everything after it)", name, lockedAnswers, want)
			}
		}
	})
	// The registration that locks records the lock event, once, under the login's company; attempts
	// before and after record none. A clear after it records the unlock.
	//
	// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
	t.Run("TheRegistrationThatLocksAnnouncesItOnce", func(t *testing.T) { // arch-test:serial shares the parent's database
		fix := newOutboxFixture(t)
		logins, m := seedLogin(t, faketest.New(t).Email("lock-event"))
		before := len(drainOutboxRows(t, fix))
		for i := range person.MaxFailedLogins + 3 {
			at := lockoutBase.Add(time.Duration(i) * time.Second)
			if _, err := registerOne(t, logins, m.ID(), at); err != nil {
				t.Fatal(err)
			}
			if n := len(drainOutboxRows(t, fix)) - before; n != 0 && i < person.MaxFailedLogins-1 {
				t.Fatalf("attempt %d: the registration wrote %d events", i+1, n)
			}
		}
		if _, err := logins.UpdateByIDOnSuccessfulLogin(t.Context(), m.ID(), lockoutBase.Add(person.LockoutDuration+time.Hour), time.Time{}); err != nil {
			t.Fatal(err)
		}
		rows := drainOutboxRows(t, fix)[before:]
		got := map[string]int{}
		for _, r := range rows {
			got[r.Message.Metadata.Get(messaging.HeaderEventType)]++
			if et := r.Message.Metadata.Get(messaging.HeaderEventType); et == "identity.person_account_locked.v1" && !strings.Contains(string(r.Message.Payload), m.TenantID().String()) {
				t.Fatalf("the lock event does not name the login's company: %s", r.Message.Payload)
			}
		}
		if got["identity.person_account_locked.v1"] != 1 || got["identity.person_account_unlocked.v1"] != 1 || len(rows) != 2 {
			t.Fatalf("event types %v: want exactly one identity.person_account_locked.v1 and one unlocked", got)
		}
	})
	// One attempt counts on each login it names, each on its own row; a clear of one never
	// touches the other (fix round 1, C1).
	t.Run("EachLoginCountsAndClearsOnItsOwnRow", func(t *testing.T) { // arch-test:serial shares the parent's database
		logins, x := seedLogin(t, "two-x-"+ids.NewV7().String()[24:]+"@example.test")
		_, z := seedLogin(t, "two-z-"+ids.NewV7().String()[24:]+"@example.test")
		for i := range person.MaxFailedLogins - 1 {
			outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []memberid.ID{z.ID(), x.ID()}, login.StandardLockoutPolicy(), lockoutBase.Add(time.Duration(i)*time.Second))
			if err != nil || len(outs) != 2 || outs[x.ID()].FailedCount != i+1 || outs[z.ID()].FailedCount != i+1 {
				t.Fatalf("attempt %d: %+v (%v), want both logins at %d", i+1, outs, err, i+1)
			}
		}
		if c, err := logins.UpdateByIDOnSuccessfulLogin(t.Context(), x.ID(), lockoutBase.Add(time.Minute), time.Time{}); err != nil || !c.Cleared {
			t.Fatalf("clear x: %+v (%v)", c, err)
		}
		gx, _ := logins.GetByID(t.Context(), x.ID())
		gz, _ := logins.GetByID(t.Context(), z.ID())
		if gx.FailedLoginCount() != 0 || gz.FailedLoginCount() != person.MaxFailedLogins-1 {
			t.Fatalf("after clearing x: x=%d z=%d, want 0 and %d", gx.FailedLoginCount(), gz.FailedLoginCount(), person.MaxFailedLogins-1)
		}
		o, err := registerOne(t, logins, z.ID(), lockoutBase.Add(2*time.Minute))
		if err != nil || !o.JustLocked {
			t.Fatalf("z's tenth: %+v (%v), want it locked", o, err)
		}
	})
	// The revert statement and Login.RevertFailedLogin agree (ADR 0079 amendment fix round 2): after
	// each sequence an attempt registered and then reverted leaves the row as the aggregate leaves it —
	// back to what it found when untouched since, its own count off after a later failure, its own lock
	// lifted and anyone else's kept.
	t.Run("UpdateByIDOnAcceptedElsewhere_MatchesTheAggregatePolicy", func(t *testing.T) { // arch-test:serial shares the parent's database
		for name, offsets := range lockoutSequences() {
			for _, later := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, a later failure %v", name, later), func(t *testing.T) {
					t.Parallel()
					logins, m := seedLogin(t, "revert-"+ids.NewV7().String()[24:]+"@example.test")
					agg, err := login.New(login.OwnerOf(m), person.NewSecurityStamp(ids.NewV7()))
					if err != nil {
						t.Fatal(err)
					}
					for i, off := range offsets[:len(offsets)-1] {
						if _, err := registerOne(t, logins, m.ID(), lockoutBase.Add(off)); err != nil {
							t.Fatalf("attempt %d: %v", i+1, err)
						}
						agg.RegisterFailedLogin(lockoutBase.Add(off))
					}
					at := lockoutBase.Add(offsets[len(offsets)-1])
					mine, err := registerOne(t, logins, m.ID(), at)
					if err != nil {
						t.Fatal(err)
					}
					aggMine := registerAggregate(agg, at)
					if mine.FailedCount != aggMine.FailedCount || mine.JustLocked != aggMine.JustLocked || !sameState(mine.Before, aggMine.Before) {
						t.Fatalf("the registration: statement %+v, aggregate %+v", mine, aggMine)
					}
					if later {
						if _, err := registerOne(t, logins, m.ID(), at.Add(time.Second)); err != nil {
							t.Fatal(err)
						}
						agg.RegisterFailedLogin(at.Add(time.Second))
					}
					if err := logins.UpdateByIDOnAcceptedElsewhere(t.Context(), m.ID(), mine, at, at); err != nil {
						t.Fatal(err)
					}
					agg.RevertFailedLogin(aggMine, at, at)
					got, err := logins.GetByID(t.Context(), m.ID())
					if err != nil {
						t.Fatal(err)
					}
					if got.FailedLoginCount() != agg.FailedLoginCount() || !got.LastFailedLoginAt().Equal(agg.LastFailedLoginAt()) || !got.LockedUntil().Equal(agg.LockedUntil()) {
						t.Fatalf("after the revert: statement count %d last %v lock %v, aggregate count %d last %v lock %v",
							got.FailedLoginCount(), got.LastFailedLoginAt(), got.LockedUntil(), agg.FailedLoginCount(), agg.LastFailedLoginAt(), agg.LockedUntil())
					}
				})
			}
		}
	})
	// A revert that lifts the attempt's own lock records the unlock, closing the lock the
	// registration announced.
	//
	// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
	t.Run("UpdateByIDOnAcceptedElsewhere_AnUndoneLockIsAnnouncedUnlocked", func(t *testing.T) { // arch-test:serial shares the parent's database
		fix := newOutboxFixture(t)
		logins, m := seedLogin(t, faketest.New(t).Email("revert-event"))
		for i := range person.MaxFailedLogins - 1 {
			if _, err := registerOne(t, logins, m.ID(), lockoutBase.Add(time.Duration(i)*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		before := len(drainOutboxRows(t, fix))
		at := lockoutBase.Add(time.Minute)
		tenth, err := registerOne(t, logins, m.ID(), at)
		if err != nil || !tenth.JustLocked {
			t.Fatalf("the tenth: %+v (%v), want it locked", tenth, err)
		}
		if err := logins.UpdateByIDOnAcceptedElsewhere(t.Context(), m.ID(), tenth, at, at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		got, err := logins.GetByID(t.Context(), m.ID())
		if err != nil {
			t.Fatal(err)
		}
		if got.IsLocked(at) || got.FailedLoginCount() != person.MaxFailedLogins-1 {
			t.Fatalf("after the revert: locked %v count %d, want open at %d", got.IsLocked(at), got.FailedLoginCount(), person.MaxFailedLogins-1)
		}
		assertLockThenUnlock(t, drainOutboxRows(t, fix)[before:], at, at.Add(time.Second))
	})
	t.Run("UpdateByIDOnSuccessfulLogin_UnknownLoginIsNotFound", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		repo := adapters.NewLoginRepository(pool, pg.NewTransactor(pool))
		_, err := repo.UpdateByIDOnSuccessfulLogin(t.Context(), memberid.ID(ids.NewV7().String()), lockoutBase, time.Time{})
		if !errors.Is(err, login.ErrNotFound) {
			t.Fatalf("err = %v, want login.ErrNotFound", err)
		}
		outs, err := repo.UpdateByIDsOnFailedLogins(t.Context(), []memberid.ID{memberid.ID(ids.NewV7().String())}, login.StandardLockoutPolicy(), lockoutBase)
		if err != nil || len(outs) != 0 {
			t.Fatalf("an unknown login counted: %+v (%v)", outs, err)
		}
	})
	// What the phantom table holds: a 32-byte HMAC, never the address, never a plain
	// or unsalted hash of it, and a different server secret gives a different key.
	t.Run("StoresNoEmailOnlyAnHMAC", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		local := "victim-" + ids.NewV7().String()[24:]
		addr, _ := email.New(local + "@example.test")
		a := adapters.NewPhantomLockoutRepository(pool, tx, []byte("server-secret-A-0123456789abcdef"))
		b := adapters.NewPhantomLockoutRepository(pool, tx, []byte("server-secret-B-0123456789abcdef"))
		for _, r := range []*adapters.PhantomLockoutRepository{a, b} {
			if _, err := r.RegisterFailure(t.Context(), addr, login.StandardLockoutPolicy(), lockoutBase); err != nil {
				t.Fatal(err)
			}
		}
		// Both repositories counted the SAME address under their own key: two rows.
		plainSHA := sha256.Sum256([]byte(addr.String()))
		var keys [][]byte
		for _, row := range seedtest.PhantomRowsAt(t.Context(), t, pool, lockoutBase) {
			key, js := row.Key, row.JSON
			if len(key) != 32 {
				t.Fatalf("key is %d bytes, want an HMAC-SHA-256 (32)", len(key))
			}
			if string(key) == string(plainSHA[:]) || string(key) == addr.String() {
				t.Fatal("the key is the address or an unsalted SHA-256 of it")
			}
			if strings.Contains(strings.ToLower(js), local) {
				t.Fatalf("the row mentions the address: %s", js)
			}
			keys = append(keys, key)
		}
		// The table is shared with parallel tests; the two keys of THIS address are
		// among the rows and differ from each other.
		var mine [][]byte
		for _, k := range keys {
			if a.KeyForTest(addr) == string(k) || b.KeyForTest(addr) == string(k) {
				mine = append(mine, k)
			}
		}
		if len(mine) != 2 || string(mine[0]) == string(mine[1]) {
			t.Fatalf("expected two distinct keys for one address under two secrets, got %d", len(mine))
		}
	})
	// The statement takes its thresholds from the policy it is handed and agrees with the aggregate
	// under that same policy, whatever the policy is (M1: the SQL has no knobs of its own).
	t.Run("SQLMatchesTheAggregatePolicy", func(t *testing.T) { // arch-test:serial shares the parent's database
		policies := map[string]login.LockoutPolicy{
			"standard":       login.StandardLockoutPolicy(),
			"strict":         {MaxFailures: 3, Window: 2 * time.Minute, LockFor: time.Minute},
			"lenient":        {MaxFailures: 25, Window: time.Hour, LockFor: 5 * time.Minute},
			"single failure": {MaxFailures: 1, Window: 30 * time.Second, LockFor: 10 * time.Second},
		}
		for pname, policy := range policies {
			for name, offsets := range policySequences(policy) {
				t.Run(pname+"/"+name, func(t *testing.T) {
					t.Parallel()
					logins, m := seedLogin(t, "policy-"+ids.NewV7().String()[24:]+"@example.test")
					agg, err := login.New(login.OwnerOf(m), person.NewSecurityStamp(ids.NewV7()))
					if err != nil {
						t.Fatal(err)
					}
					for i, off := range offsets {
						now := lockoutBase.Add(off)
						was := agg.IsLocked(now)
						agg.RegisterFailedLoginUnder(policy, now)
						want := step{agg.FailedLoginCount(), agg.LockedUntil(), !was && agg.IsLocked(now)}
						outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []memberid.ID{m.ID()}, policy, now)
						if err != nil {
							t.Fatalf("attempt %d: %v", i+1, err)
						}
						o := outs[m.ID()]
						got := step{o.FailedCount, o.LockedUntil, o.JustLocked}
						if got.count != want.count || !got.locked.Equal(want.locked) || got.justLocked != want.justLocked {
							t.Fatalf("attempt %d at +%v under %+v: statement %+v, aggregate %+v", i+1, off, policy, got, want)
						}
					}
				})
			}
		}
	})
}

// sameState compares two stored counters, instant by instant.
func sameState(a, b person.LockoutState) bool {
	return a.FailedCount == b.FailedCount && a.LastFailedAt.Equal(b.LastFailedAt) && a.LockedUntil.Equal(b.LockedUntil)
}

// registerAggregate counts one failed attempt on the aggregate and answers the outcome the
// statement answers, Before included.
func registerAggregate(l *login.Login, now time.Time) person.LockoutOutcome {
	before := person.LockoutState{FailedCount: l.FailedLoginCount(), LastFailedAt: l.LastFailedLoginAt(), LockedUntil: l.LockedUntil()}
	was := l.IsLocked(now)
	l.RegisterFailedLogin(now)
	return person.LockoutOutcome{FailedCount: l.FailedLoginCount(), LockedUntil: l.LockedUntil(), JustLocked: !was && l.IsLocked(now), Before: before}
}

// policySequences are attempt times, derived from p, that hit every edge of its rule: the
// threshold inside one window, attempts while locked, a window that elapses mid-run, a lock that
// expires (then a fresh run), and a failure exactly one window old.
func policySequences(p login.LockoutPolicy) map[string][]time.Duration {
	secs := func(n int, step time.Duration) []time.Duration {
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = time.Duration(i) * step
		}
		return out
	}
	n := p.MaxFailures
	last := time.Duration(n-1) * time.Second
	return map[string][]time.Duration{
		"threshold in one window":         secs(n, time.Second),
		"attempts while locked":           secs(n+4, time.Second),
		"window elapses before threshold": append(secs(n-1, time.Second), last+p.Window+time.Second, last+p.Window+2*time.Second),
		"exactly one window old":          append(secs(n-1, time.Second), last-time.Second+p.Window, last-time.Second+p.Window+time.Second),
		"lock expires then a fresh run":   append(secs(n, time.Second), last+p.LockFor+p.Window+time.Minute, last+p.LockFor+p.Window+time.Minute+time.Second),
		"lock expires inside the window":  append(secs(n, time.Second), last-time.Second+p.LockFor+time.Second, last-time.Second+p.LockFor+2*time.Second),
	}
}

// assertLockThenUnlock is that rows are one lock's event, at lockedAt, then its unlock's, at unlockedAt.
func assertLockThenUnlock(t *testing.T, rows []messagingtest.OutboxRow, lockedAt, unlockedAt time.Time) {
	t.Helper()
	want := []struct {
		event string
		at    time.Time
	}{{"identity.person_account_locked.v1", lockedAt}, {"identity.person_account_unlocked.v1", unlockedAt}}
	if len(rows) != len(want) {
		t.Fatalf("%d events, want the lock then the unlock", len(rows))
	}
	for i, w := range want {
		var got struct {
			At time.Time `json:"occurred_at_utc"`
		}
		if err := json.Unmarshal(rows[i].Message.Payload, &got); err != nil {
			t.Fatal(err)
		}
		if event := rows[i].Message.Metadata.Get(messaging.HeaderEventType); event != w.event || !got.At.Equal(w.at) {
			t.Fatalf("event %d: %s at %v, want %s at %v", i, event, got.At, w.event, w.at)
		}
	}
}

// The lock and its notice commit together: with an outbox that refuses the row, none of the
// attempt that would lock the login, the batch that would lock several, or either way of lifting the
// attempt's own lock takes effect.
func TestLockNotice_CommitsWithTheLockOrNotAtAll(t *testing.T) {
	t.Parallel()
	logins, m := seedLogin(t, faketest.New(t).Email("lock-atomic"))
	for i := range person.MaxFailedLogins - 1 {
		if _, err := registerOne(t, logins, m.ID(), lockoutBase.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	// Not cancelled: the connection closes from a t.Cleanup, which runs after t.Context() is done.
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	q := tsdb.New(owner)
	refuse := func() {
		t.Helper()
		if err := q.CreateFailOutboxFunction(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := q.CreateFailOutboxTrigger(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	allow := func() {
		t.Helper()
		if err := q.DropFailOutboxFunction(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	at := lockoutBase.Add(time.Minute)
	stored := func() (int, bool) {
		t.Helper()
		got, err := logins.GetByID(t.Context(), m.ID())
		if err != nil {
			t.Fatal(err)
		}
		return got.FailedLoginCount(), got.IsLocked(at)
	}

	refuse()
	_, err = registerOne(t, logins, m.ID(), at)
	if count, locked := stored(); err == nil || locked || count != person.MaxFailedLogins-1 {
		t.Fatalf("locking with a refusing outbox: err %v, locked %v, count %d; want an error and nothing written", err, locked, count)
	}
	allow()
	tenth, err := registerOne(t, logins, m.ID(), at)
	if err != nil || !tenth.JustLocked {
		t.Fatalf("the tenth: %+v (%v), want it locked", tenth, err)
	}

	refuse()
	err = logins.UpdateByIDOnAcceptedElsewhere(t.Context(), m.ID(), tenth, at, at)
	if count, locked := stored(); err == nil || !locked || count != person.MaxFailedLogins {
		t.Fatalf("lifting with a refusing outbox: err %v, locked %v, count %d; want an error and the lock kept", err, locked, count)
	}
	allow()

	// The login's own success lifts the same lock: refused, then in order behind the lock's event.
	fix := newOutboxFixture(t)
	before := len(drainOutboxRows(t, fix)) - 1 // the tenth's lock event
	liftAt := at.Add(time.Second)
	refuse()
	_, err = logins.UpdateByIDOnSuccessfulLogin(t.Context(), m.ID(), liftAt, tenth.LockedUntil)
	if count, locked := stored(); err == nil || !locked || count != person.MaxFailedLogins {
		t.Fatalf("lifting on success with a refusing outbox: err %v, locked %v, count %d; want an error and the lock kept", err, locked, count)
	}
	allow()
	if cleared, err := logins.UpdateByIDOnSuccessfulLogin(t.Context(), m.ID(), liftAt, tenth.LockedUntil); err != nil || !cleared.Cleared {
		t.Fatalf("lifting on success: %+v (%v)", cleared, err)
	}
	assertLockThenUnlock(t, drainOutboxRows(t, fix)[before:], at, liftAt)

	// A batch: two logins one short of the lock and a fresh one. All of it, or none.
	_, a := seedLogin(t, faketest.New(t).Email("lock-batch-a"))
	_, b := seedLogin(t, faketest.New(t).Email("lock-batch-b"))
	_, c := seedLogin(t, faketest.New(t).Email("lock-batch-c"))
	batch := []memberid.ID{a.ID(), b.ID(), c.ID()}
	for i := range person.MaxFailedLogins - 1 {
		for _, id := range []memberid.ID{a.ID(), c.ID()} {
			if _, err := registerOne(t, logins, id, lockoutBase.Add(time.Duration(i)*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
	}
	counts := func() (out [3]int) {
		t.Helper()
		for i, id := range batch {
			got, err := logins.GetByID(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			out[i] = got.FailedLoginCount()
		}
		return out
	}
	before = len(drainOutboxRows(t, fix))
	refuse()
	_, err = logins.UpdateByIDsOnFailedLogins(t.Context(), batch, login.StandardLockoutPolicy(), at)
	if got := counts(); err == nil || got != [3]int{person.MaxFailedLogins - 1, 0, person.MaxFailedLogins - 1} {
		t.Fatalf("a batch with a refusing outbox: err %v, counts %v; want an error and nothing written", err, got)
	}
	allow()
	if _, err := logins.UpdateByIDsOnFailedLogins(t.Context(), batch, login.StandardLockoutPolicy(), at); err != nil {
		t.Fatal(err)
	}
	locked := map[string]bool{}
	for _, r := range drainOutboxRows(t, fix)[before:] {
		var got struct {
			MembershipID string `json:"membership_id"`
		}
		if err := json.Unmarshal(r.Message.Payload, &got); err != nil {
			t.Fatal(err)
		}
		if event := r.Message.Metadata.Get(messaging.HeaderEventType); event != "identity.person_account_locked.v1" || locked[got.MembershipID] {
			t.Fatalf("event %s for %s, want one lock event for each login locked", event, got.MembershipID)
		}
		locked[got.MembershipID] = true
	}
	if len(locked) != 2 || !locked[a.ID().String()] || !locked[c.ID().String()] {
		t.Fatalf("lock events for %v, want the two logins the batch locked", locked)
	}
}
