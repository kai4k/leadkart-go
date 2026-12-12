//go:build integration

// arch-test:no-timeout-needed — shares the package's pgtest container; execution
//   is bounded by the pgxpool conn timeouts and the package-level test timeout.
//
// arch-test:raw-sql-justified — TestPhantomLockoutRepository_StoresNoEmailOnlyAnHMAC
//   and the purge test read identity.login_phantom_failures directly: what is IN
//   the table (and that it holds no address) is the contract, and the adapter
//   deliberately exposes no read of keys.
//
// SQL-CONTRACT COVERAGE (ADR 0062): the atomic failed-login statements of
// identity.membership_logins (RegisterLoginFailedLogins, the lockout is per login since
// the ADR 0079 amendment fix round 1) and identity.login_phantom_failures
// (RegisterPhantomLoginFailure) behave exactly like the aggregate's own policy
// (login.RegisterFailedLogin), serialise concurrent attempts on the row, count each
// login of one attempt on its own row, and the phantom table holds no address.

package adapters_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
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
		MembershipID: membership.ID(ids.NewV7().String()), PersonID: person.ID(ids.NewV7().String()), TenantID: newTenant(t).ID(),
	})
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
		return true, l.ChangePassword(hash, testNow)
	}); err != nil {
		t.Fatal(err)
	}
	return logins, m
}

// registerOne counts one failed attempt on m's login through the statement.
func registerOne(t *testing.T, logins *adapters.LoginRepository, m membership.ID, now time.Time) (person.LockoutOutcome, error) {
	t.Helper()
	outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m}, login.StandardLockoutPolicy(), now)
	if err != nil {
		return person.LockoutOutcome{}, err
	}
	o, ok := outs[m]
	if !ok {
		t.Errorf("no outcome for login %s", m)
	}
	return o, nil
}

// The logins statement and the Login aggregate agree on every sequence. The
// statement is a second implementation of the policy the aggregate states; this is
// what stops them drifting.
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestLoginRepository_RegisterFailedLogins_MatchesTheAggregatePolicy(t *testing.T) {
	t.Parallel()
	for name, offsets := range lockoutSequences() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logins, m := seedLogin(t, "lockout-"+ids.NewV7().String()[24:]+"@example.test")
			want := aggregateRun(t, offsets)
			for i, off := range offsets {
				out, err := registerOne(t, logins, m.ID(), lockoutBase.Add(off))
				if err != nil {
					t.Fatalf("attempt %d: %v", i+1, err)
				}
				got := step{out.FailedCount, out.LockedUntil, out.JustLocked}
				if got.count != want[i].count || !got.locked.Equal(want[i].locked) || got.justLocked != want[i].justLocked {
					t.Fatalf("attempt %d at +%v: statement %+v, aggregate %+v", i+1, off, got, want[i])
				}
			}
		})
	}
}

// The phantom statement follows the same policy as well.
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestPhantomLockoutRepository_RegisterFailure_MatchesTheAggregatePolicy(t *testing.T) {
	t.Parallel()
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
}

// Concurrent attempts on one row are serialised by the statement: counts 1..N each
// seen exactly once (no lost update), the lock is crossed by exactly one attempt,
// and everything after it reports the same lock.
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestRegisterFailedLogins_ConcurrentAttemptsAreSerialisedOnTheRow(t *testing.T) {
	t.Parallel()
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
}

// The registration records no event (fix round 3, N4): the lock is announced by AddLockEvents
// once the attempt's outcome is known, once, under the login's company, and only for the attempt
// that locked; attempts before and after announce none. Announcing the same lock again (a retry
// after an ambiguous commit, fix round 4, R3-3) records nothing more. A clear after it records the
// unlock.
//
// arch-test:no-parallel — subscriber-fixture test; uses TruncateAll
// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
func TestLoginRepository_TheLockIsAnnouncedOnceByAddLockEvents(t *testing.T) {
	sharedPG.TruncateAll(t)
	fix := newOutboxFixture(t)
	logins, m := seedLogin(t, "lock-event@example.test")
	before := len(drainOutboxRows(t, fix))
	var crossing map[membership.ID]person.LockoutOutcome
	var crossedAt time.Time
	for i := range person.MaxFailedLogins + 3 {
		at := lockoutBase.Add(time.Duration(i) * time.Second)
		outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m.ID()}, login.StandardLockoutPolicy(), at)
		if err != nil {
			t.Fatal(err)
		}
		if outs[m.ID()].JustLocked {
			crossing, crossedAt = outs, at
		}
		if n := len(drainOutboxRows(t, fix)) - before; n != 0 && i < person.MaxFailedLogins-1 {
			t.Fatalf("attempt %d: the registration wrote %d events", i+1, n)
		}
		if err := logins.AddLockEvents(t.Context(), outs, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := logins.AddLockEvents(t.Context(), crossing, crossedAt); err != nil {
		t.Fatal(err)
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
}

// One attempt counts on each login it names, each on its own row; a clear of one never
// touches the other (fix round 1, C1).
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestLoginRepository_EachLoginCountsAndClearsOnItsOwnRow(t *testing.T) {
	t.Parallel()
	logins, x := seedLogin(t, "two-x-"+ids.NewV7().String()[24:]+"@example.test")
	_, z := seedLogin(t, "two-z-"+ids.NewV7().String()[24:]+"@example.test")
	for i := range person.MaxFailedLogins - 1 {
		outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{z.ID(), x.ID()}, login.StandardLockoutPolicy(), lockoutBase.Add(time.Duration(i)*time.Second))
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
}

// The revert statement and Login.RevertFailedLogin agree (ADR 0079 amendment fix round 2): after
// each sequence an attempt registered and then reverted leaves the row as the aggregate leaves it —
// back to what it found when untouched since, its own count off after a later failure, its own lock
// lifted and anyone else's kept.
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestLoginRepository_UpdateByIDOnAcceptedElsewhere_MatchesTheAggregatePolicy(t *testing.T) {
	t.Parallel()
	for name, offsets := range lockoutSequences() {
		for _, later := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a later failure %v", name, later), func(t *testing.T) {
				t.Parallel()
				logins, m := seedLogin(t, "revert-"+ids.NewV7().String()[24:]+"@example.test")
				agg, err := login.New(login.OwnerOf(m))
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
				if err := logins.UpdateByIDOnAcceptedElsewhere(t.Context(), m.ID(), mine, at); err != nil {
					t.Fatal(err)
				}
				agg.RevertFailedLogin(aggMine, at)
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

// A revert that lifts the attempt's own lock records nothing (fix round 3, N4): the registration
// announced no lock, so the attempt's net effect is none.
//
// arch-test:no-parallel — subscriber-fixture test; uses TruncateAll
// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
func TestLoginRepository_UpdateByIDOnAcceptedElsewhere_AnUndoneLockLeavesNoEvent(t *testing.T) {
	sharedPG.TruncateAll(t)
	fix := newOutboxFixture(t)
	logins, m := seedLogin(t, "revert-event@example.test")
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
	if err := logins.UpdateByIDOnAcceptedElsewhere(t.Context(), m.ID(), tenth, at); err != nil {
		t.Fatal(err)
	}
	got, err := logins.GetByID(t.Context(), m.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.IsLocked(at) || got.FailedLoginCount() != person.MaxFailedLogins-1 {
		t.Fatalf("after the revert: locked %v count %d, want open at %d", got.IsLocked(at), got.FailedLoginCount(), person.MaxFailedLogins-1)
	}
	if rows := drainOutboxRows(t, fix)[before:]; len(rows) != 0 {
		t.Fatalf("%d events for an attempt whose net effect is none", len(rows))
	}
}

// AddLockEvents announces only a lock that still stands (fix round 4, R3-3): an attempt locked the
// login, then the lock was lifted before the announcement (the attempt's own acceptance undid it,
// or an admin's reset cleared it): nothing is announced, so the company never reads a lock after
// its unlock.
//
// arch-test:no-parallel — subscriber-fixture test; uses TruncateAll
// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
func TestLoginRepository_AddLockEvents_ALockLiftedBeforeTheAnnouncementIsNotAnnounced(t *testing.T) {
	sharedPG.TruncateAll(t)
	fix := newOutboxFixture(t)
	lift := map[string]func(t *testing.T, logins *adapters.LoginRepository, id membership.ID, o person.LockoutOutcome, at time.Time){
		"undone by the attempt's acceptance": func(t *testing.T, logins *adapters.LoginRepository, id membership.ID, o person.LockoutOutcome, at time.Time) {
			if err := logins.UpdateByIDOnAcceptedElsewhere(t.Context(), id, o, at); err != nil {
				t.Fatal(err)
			}
		},
		"cleared by a success that may clear it": func(t *testing.T, logins *adapters.LoginRepository, id membership.ID, o person.LockoutOutcome, at time.Time) {
			if c, err := logins.UpdateByIDOnSuccessfulLogin(t.Context(), id, at, o.LockedUntil); err != nil || !c.Cleared {
				t.Fatalf("clear: %+v (%v)", c, err)
			}
		},
	}
	for name, liftIt := range lift {
		// arch-test:serial — each case counts the outbox rows it adds; a sibling's rows would land in its count.
		t.Run(name, func(t *testing.T) {
			logins, m := seedLogin(t, "lifted-"+ids.NewV7().String()[24:]+"@example.test")
			for i := range person.MaxFailedLogins - 1 {
				if _, err := registerOne(t, logins, m.ID(), lockoutBase.Add(time.Duration(i)*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			at := lockoutBase.Add(time.Minute)
			outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m.ID()}, login.StandardLockoutPolicy(), at)
			if err != nil || !outs[m.ID()].JustLocked {
				t.Fatalf("the tenth: %+v (%v), want it locked", outs, err)
			}
			liftIt(t, logins, m.ID(), outs[m.ID()], at)
			before := len(drainOutboxRows(t, fix))
			if err := logins.AddLockEvents(t.Context(), outs, at); err != nil {
				t.Fatal(err)
			}
			if rows := drainOutboxRows(t, fix)[before:]; len(rows) != 0 {
				t.Fatalf("%d events announcing a lock that no longer stands", len(rows))
			}
		})
	}
}

// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestLoginRepository_UpdateByIDOnSuccessfulLogin_UnknownLoginIsNotFound(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	repo := adapters.NewLoginRepository(pool, pg.NewTransactor(pool))
	_, err := repo.UpdateByIDOnSuccessfulLogin(t.Context(), membership.ID(ids.NewV7().String()), lockoutBase, time.Time{})
	if !errors.Is(err, login.ErrNotFound) {
		t.Fatalf("err = %v, want login.ErrNotFound", err)
	}
	outs, err := repo.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{membership.ID(ids.NewV7().String())}, login.StandardLockoutPolicy(), lockoutBase)
	if err != nil || len(outs) != 0 {
		t.Fatalf("an unknown login counted: %+v (%v)", outs, err)
	}
}

// What the phantom table holds: a 32-byte HMAC, never the address, never a plain
// or unsalted hash of it, and a different server secret gives a different key.
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestPhantomLockoutRepository_StoresNoEmailOnlyAnHMAC(t *testing.T) {
	t.Parallel()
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
	rows, err := pool.Query(t.Context(), `SELECT key, row_to_json(t)::text FROM identity.login_phantom_failures t
		WHERE last_failed_at = $1 AND failed_count = 1`, lockoutBase)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plainSHA := sha256.Sum256([]byte(addr.String()))
	var keys [][]byte
	for rows.Next() {
		var key []byte
		var js string
		if err := rows.Scan(&key, &js); err != nil {
			t.Fatal(err)
		}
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
	if err := rows.Err(); err != nil {
		t.Fatal(err)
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
}

// The purge deletes rows whose window AND lock have both passed, only those, and
// no more than the batch size per call.
//
// arch-test:no-parallel — purges the shared table, so it must not overlap other
// tests' rows; uses TruncateAll.
func TestPhantomLockoutRepository_PurgeExpired_DeletesOnlyDeadRowsInBatches(t *testing.T) {
	sharedPG.TruncateAll(t)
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
	var left int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.login_phantom_failures`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("%d rows left (err %v), want fresh + locked", left, err)
	}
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

// The statement takes its thresholds from the policy it is handed and agrees with the aggregate
// under that same policy, whatever the policy is (M1: the SQL has no knobs of its own).
//
// arch-test:parallel-safe — shared pgtest container; every case owns a unique email (person row or
// phantom key), so rows never overlap; no TruncateAll, no process-global state.
func TestLockout_SQLMatchesTheAggregatePolicy(t *testing.T) {
	t.Parallel()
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
				agg, err := login.New(login.OwnerOf(m))
				if err != nil {
					t.Fatal(err)
				}
				for i, off := range offsets {
					now := lockoutBase.Add(off)
					was := agg.IsLocked(now)
					agg.RegisterFailedLoginUnder(policy, now)
					want := step{agg.FailedLoginCount(), agg.LockedUntil(), !was && agg.IsLocked(now)}
					outs, err := logins.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m.ID()}, policy, now)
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
}
