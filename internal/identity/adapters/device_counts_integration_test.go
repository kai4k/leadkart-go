//go:build integration

// arch-test:no-timeout-needed — shares the package's pgtest container; execution
//   is bounded by the pgxpool conn timeouts and the package-level test timeout.
//
// arch-test:raw-sql-justified — the tests read and seed identity.login_device_failures directly:
//   what is IN the table (a keyed digest and a count, never a device id) and which rows an admin
//   reset or the purge leaves is the contract, and the adapter deliberately exposes no read of rows.
//
// SQL-CONTRACT COVERAGE (ADR 0062): the known browsers' statements (RegisterLoginDeviceFailures,
// RevertLoginDeviceFailure, RegisterLoginDeviceSuccess) behave exactly like login.Counter, the rule
// the login's own statements are pinned to; they serialise concurrent attempts on the browser's row;
// a login's admin reset deletes that login's browser rows and no other login's; the purge keeps live
// rows; and the table holds a digest only.

package adapters_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

func newDigest(t *testing.T) login.DeviceDigest {
	t.Helper()
	var d login.DeviceDigest
	copy(d[:], ids.NewV7().String()+ids.NewV7().String())
	return d
}

func deviceRegister(t *testing.T, c login.AttemptCounter, m membership.ID, now time.Time) person.LockoutOutcome {
	t.Helper()
	outs, err := c.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m}, login.StandardLockoutPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	o, ok := outs[m]
	if !ok {
		t.Fatalf("no outcome for login %s", m)
	}
	return o
}

// deviceRow reads one browser's row (zero state when it has none).
func deviceRow(t *testing.T, m membership.ID, d login.DeviceDigest) (person.LockoutState, bool) {
	t.Helper()
	var (
		s      person.LockoutState
		last   *time.Time
		locked *time.Time
	)
	err := sharedPG.Pool().QueryRow(t.Context(), `SELECT failed_count, last_failed_at, locked_until
		FROM identity.login_device_failures WHERE membership_id = $1::uuid AND device_key = $2`, m.String(), d[:]).
		Scan(&s.FailedCount, &last, &locked)
	if err != nil {
		return person.LockoutState{}, false
	}
	if last != nil {
		s.LastFailedAt = *last
	}
	if locked != nil {
		s.LockedUntil = *locked
	}
	return s, true
}

func deviceRowCount(t *testing.T, m membership.ID) int {
	t.Helper()
	var n int
	if err := sharedPG.Pool().QueryRow(t.Context(), `SELECT count(*) FROM identity.login_device_failures WHERE membership_id = $1::uuid`, m.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The known browsers' statement and login.Counter agree on every sequence, for the registration, the
// revert and the success clear. The statement is a second implementation of the rule the Counter
// states; this is what stops them drifting.
//
// arch-test:parallel-safe — shared pgtest container; every case owns a fresh login and device digest,
// so rows never overlap; no TruncateAll, no process-global state.
func TestDeviceCounts_MatchTheAggregatePolicy(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	for name, offsets := range lockoutSequences() {
		for _, later := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a later failure %v", name, later), func(t *testing.T) {
				t.Parallel()
				_, m := seedLogin(t, "dev-parity-"+ids.NewV7().String()[24:]+"@example.test")
				dg := newDigest(t)
				counter := devices.On(dg)
				var model login.Counter
				policy := login.StandardLockoutPolicy()
				for i, off := range offsets[:len(offsets)-1] {
					now := lockoutBase.Add(off)
					got := deviceRegister(t, counter, m.ID(), now)
					want := model.Register(policy, now)
					if got.FailedCount != model.Failed() || !got.LockedUntil.Equal(model.LockedUntil()) || got.JustLocked != want {
						t.Fatalf("attempt %d at +%v: statement %+v, counter count=%d lock=%v just=%v", i+1, off, got, model.Failed(), model.LockedUntil(), want)
					}
				}
				at := lockoutBase.Add(offsets[len(offsets)-1])
				before := model.State()
				mine := deviceRegister(t, counter, m.ID(), at)
				justLocked := model.Register(policy, at)
				if mine.FailedCount != model.Failed() || mine.JustLocked != justLocked || !sameState(mine.Before, before) {
					t.Fatalf("the registration: statement %+v, counter count=%d just=%v before=%+v", mine, model.Failed(), justLocked, before)
				}
				if later {
					deviceRegister(t, counter, m.ID(), at.Add(time.Second))
					model.Register(policy, at.Add(time.Second))
				}
				if err := counter.UpdateByIDOnAcceptedElsewhere(t.Context(), m.ID(), mine, at); err != nil {
					t.Fatal(err)
				}
				model.Revert(mine, at)
				row, _ := deviceRow(t, m.ID(), dg)
				if !sameState(row, model.State()) {
					t.Fatalf("after the revert: statement %+v, counter %+v", row, model.State())
				}

				// The success clear: refused under another attempt's lock, done under none or its own.
				clearAt := at.Add(2 * time.Second)
				c, err := counter.UpdateByIDOnSuccessfulLogin(t.Context(), m.ID(), clearAt, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				locked := model.IsLocked(clearAt)
				if c.Cleared == locked {
					t.Fatalf("the success clear: cleared=%v while the counter is locked=%v", c.Cleared, locked)
				}
				if !locked {
					if s, _ := deviceRow(t, m.ID(), dg); s.FailedCount != 0 || !s.LockedUntil.IsZero() {
						t.Fatalf("a cleared row holds %+v", s)
					}
				}
			})
		}
	}
}

// Two browsers, or one browser on two logins, never share a row.
//
// arch-test:parallel-safe — shared pgtest container; fresh logins and digests; no TruncateAll.
func TestDeviceCounts_EachBrowserAndLoginCountsOnItsOwnRow(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, x := seedLogin(t, "dev-x-"+ids.NewV7().String()[24:]+"@example.test")
	_, z := seedLogin(t, "dev-z-"+ids.NewV7().String()[24:]+"@example.test")
	d1, d2 := newDigest(t), newDigest(t)
	for i := range 3 {
		deviceRegister(t, devices.On(d1), x.ID(), lockoutBase.Add(time.Duration(i)*time.Second))
	}
	deviceRegister(t, devices.On(d2), x.ID(), lockoutBase)
	deviceRegister(t, devices.On(d1), z.ID(), lockoutBase)
	for _, c := range []struct {
		m    membership.ID
		d    login.DeviceDigest
		want int
	}{{x.ID(), d1, 3}, {x.ID(), d2, 1}, {z.ID(), d1, 1}} {
		if s, ok := deviceRow(t, c.m, c.d); !ok || s.FailedCount != c.want {
			t.Fatalf("row %s/%x holds %+v (found %v), want count %d", c.m, c.d[:2], s, ok, c.want)
		}
	}
	if _, ok := deviceRow(t, z.ID(), d2); ok {
		t.Fatal("a row exists for a (login, browser) never counted")
	}
}

// Concurrent attempts on one browser's row are serialised: counts 1..N each seen exactly once (no lost
// update) and the lock crossed by exactly one attempt.
//
// arch-test:parallel-safe — shared pgtest container; fresh login and digest; no TruncateAll.
func TestDeviceCounts_ConcurrentAttemptsAreSerialisedOnTheRow(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, m := seedLogin(t, "dev-conc-"+ids.NewV7().String()[24:]+"@example.test")
	counter := devices.On(newDigest(t))

	const n = 25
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
			got, err := counter.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m.ID()}, login.StandardLockoutPolicy(), lockoutBase)
			if err != nil {
				t.Errorf("attempt: %v", err)
				return
			}
			mu.Lock()
			outs = append(outs, got[m.ID()])
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	seen, locks := map[int]int{}, 0
	for _, o := range outs {
		seen[o.FailedCount]++
		if o.JustLocked {
			locks++
		}
	}
	for c := 1; c <= n; c++ {
		if seen[c] != 1 {
			t.Errorf("count %d seen %d times (a lost or duplicated update)", c, seen[c])
		}
	}
	if locks != 1 {
		t.Errorf("%d attempts reported crossing the threshold, want exactly 1", locks)
	}
}

// Two attempts on one browser's row are both counted: the second waits for the first's lock (Postgres
// reports it queued behind the holder, no sleep) and counts once the first commits, so the row reads 2.
//
// arch-test:serial — the test holds a real row lock; it runs alone.
func TestDeviceCounts_TwoConcurrentAttemptsOnOneRowAreCountedTwice(t *testing.T) {
	pool := repoFixture(t)
	uow := pg.NewTransactor(pool)
	devices := adapters.NewDeviceCountRepository(pool, uow)
	_, m := seedLogin(t, "dev-queued-"+ids.NewV7().String()[24:]+"@example.test")
	dg := newDigest(t)
	counter := devices.On(dg)

	type result struct {
		out person.LockoutOutcome
		err error
	}
	queued := make(chan result, 1)
	queuedDone := make(chan struct{})
	var first person.LockoutOutcome
	err := uow.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		outs, err := counter.UpdateByIDsOnFailedLogins(ctx, []membership.ID{m.ID()}, login.StandardLockoutPolicy(), lockoutBase)
		if err != nil {
			return err
		}
		first = outs[m.ID()]
		holder, _ := pg.TxFromContext(ctx)
		go func() {
			defer close(queuedDone)
			got, err := counter.UpdateByIDsOnFailedLogins(t.Context(), []membership.ID{m.ID()}, login.StandardLockoutPolicy(), lockoutBase.Add(time.Second))
			queued <- result{got[m.ID()], err}
		}()
		return pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(), "%login_device_failures%", holder.Conn().PgConn().PID(), queuedDone)
	})
	if err != nil {
		t.Fatalf("holder: %v", err)
	}
	r := <-queued
	if r.err != nil {
		t.Fatalf("the queued attempt: %v", r.err)
	}
	if first.FailedCount != 1 || r.out.FailedCount != 2 {
		t.Fatalf("counts %d then %d, want 1 then 2 (a lost update)", first.FailedCount, r.out.FailedCount)
	}
	if s, _ := deviceRow(t, m.ID(), dg); s.FailedCount != 2 {
		t.Fatalf("the row reads %d, want 2", s.FailedCount)
	}
}

// The company's admin reset of a login clears that login's browser rows, every browser, and no other
// login's — another company's login of the same person included.
//
// arch-test:parallel-safe — shared pgtest container; fresh logins and digests; no TruncateAll.
func TestDeviceCounts_AdminResetClearsOneLoginOnly(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	logins, a := seedLogin(t, "dev-reset-a-"+ids.NewV7().String()[24:]+"@example.test")
	_, b := seedLogin(t, "dev-reset-b-"+ids.NewV7().String()[24:]+"@example.test")
	d1, d2 := newDigest(t), newDigest(t)
	for _, m := range []membership.ID{a.ID(), b.ID()} {
		for _, d := range []login.DeviceDigest{d1, d2} {
			deviceRegister(t, devices.On(d), m, lockoutBase)
		}
	}
	hash, err := person.NewPasswordHash(strongHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := logins.UpdateByID(t.Context(), login.OwnerOf(a), func(l *login.Login) (bool, error) {
		return true, l.ResetPasswordByAdmin(hash, person.ID(ids.NewV7().String()), testNow.Add(time.Hour), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if n := deviceRowCount(t, a.ID()); n != 0 {
		t.Fatalf("the reset login keeps %d browser rows, want 0", n)
	}
	if n := deviceRowCount(t, b.ID()); n != 2 {
		t.Fatalf("the other login keeps %d browser rows, want 2", n)
	}
}

// A change of password the person makes themselves is no admin reset: the browser rows stay.
//
// arch-test:parallel-safe — shared pgtest container; fresh login and digest; no TruncateAll.
func TestDeviceCounts_APasswordChangeByThePersonKeepsTheRows(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	logins, a := seedLogin(t, "dev-change-"+ids.NewV7().String()[24:]+"@example.test")
	deviceRegister(t, devices.On(newDigest(t)), a.ID(), lockoutBase)
	hash, err := person.NewPasswordHash(strongHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := logins.UpdateByID(t.Context(), login.OwnerOf(a), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hash, testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if n := deviceRowCount(t, a.ID()); n != 1 {
		t.Fatalf("a self-service change left %d rows, want 1", n)
	}
}

// The purge deletes rows whose window and lock have passed (and cleared rows), in bounded batches, and
// keeps rows still counting or still locked.
//
// arch-test:serial — counts the purge's own deletions; runs alone so no other test's rows are in it.
func TestDeviceCounts_PurgeExpiredKeepsLiveRowsAndIsBounded(t *testing.T) {
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, m := seedLogin(t, "dev-purge-"+ids.NewV7().String()[24:]+"@example.test")
	old, live, locked := newDigest(t), newDigest(t), newDigest(t)
	deviceRegister(t, devices.On(old), m.ID(), lockoutBase)
	deviceRegister(t, devices.On(live), m.ID(), lockoutBase.Add(2*person.LockoutWindow))
	for i := range person.MaxFailedLogins {
		deviceRegister(t, devices.On(locked), m.ID(), lockoutBase.Add(2*person.LockoutWindow+time.Duration(i)*time.Second))
	}
	now := lockoutBase.Add(2*person.LockoutWindow + 30*time.Second)
	if _, err := devices.PurgeExpired(t.Context(), now, 1000); err != nil {
		t.Fatal(err)
	}
	if _, ok := deviceRow(t, m.ID(), old); ok {
		t.Error("an expired row survived the purge")
	}
	if _, ok := deviceRow(t, m.ID(), live); !ok {
		t.Error("a row still counting was purged")
	}
	if s, ok := deviceRow(t, m.ID(), locked); !ok || s.LockedUntil.IsZero() {
		t.Error("a locked row was purged")
	}

	// Bounded: a batch of 1 deletes at most 1, whatever is expired.
	for range 3 {
		deviceRegister(t, devices.On(newDigest(t)), m.ID(), lockoutBase)
	}
	n, err := devices.PurgeExpired(t.Context(), now, 1)
	if err != nil || n > 1 {
		t.Fatalf("a batch of 1 deleted %d (%v)", n, err)
	}
}

// The table holds a 32-byte keyed digest, never anything a device id could be read from: its columns
// are the login, the digest and the count, and the digest the repository stores is the one it was given.
//
// arch-test:parallel-safe — reads the table's catalogue and one fresh row; no TruncateAll.
func TestDeviceCounts_TheTableHoldsOnlyTheDigest(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, m := seedLogin(t, "dev-digest-"+ids.NewV7().String()[24:]+"@example.test")
	dg := newDigest(t)
	deviceRegister(t, devices.On(dg), m.ID(), lockoutBase)
	var key []byte
	if err := pool.QueryRow(t.Context(), `SELECT device_key FROM identity.login_device_failures WHERE membership_id = $1::uuid`, m.ID().String()).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if string(key) != string(dg[:]) || len(key) != 32 {
		t.Fatalf("stored key %x, want the %d-byte digest %x", key, len(dg), dg)
	}
	rows, err := pool.Query(t.Context(), `SELECT column_name FROM information_schema.columns
		WHERE table_schema = 'identity' AND table_name = 'login_device_failures' ORDER BY ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	if got, want := fmt.Sprint(cols), "[membership_id device_key failed_count last_failed_at locked_until]"; got != want {
		t.Fatalf("columns %s, want %s", got, want)
	}
}
