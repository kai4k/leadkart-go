package adapters_test

import (
	"context"
	"errors"
	"github.com/alicebob/miniredis/v2"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/redis/go-redis/v9"
	"io"
	"log/slog"
	"maps"
	"sync/atomic"
	"testing"
	"time"
)

// fakePersonReader is a controllable [adapters.PersonStampReader].
// SetStamp simulates password rotation bypassing the cache — needed
// for the proof-of-cache test.
type fakePersonReader struct {
	id      person.ID
	stamp   *atomic.Value // string
	session *atomic.Value // person.SessionID
	calls   *atomic.Int64
	missing bool
}

func newFakeReader(id person.ID, initialStamp string) *fakePersonReader {
	stamp := &atomic.Value{}
	stamp.Store(initialStamp)
	session := &atomic.Value{}
	session.Store(person.SessionID(testSession1))
	return &fakePersonReader{id: id, stamp: stamp, session: session, calls: &atomic.Int64{}}
}

func (f *fakePersonReader) GetSessionGuard(_ context.Context, id person.ID) (adapters.SessionGuard, error) {
	f.calls.Add(1)
	if f.missing || id != f.id {
		return adapters.SessionGuard{}, person.ErrNotFound
	}
	return guardOf(f.stamp.Load().(string), string(f.session.Load().(person.SessionID))), nil
}

// guardOf is the guard of a person with one current session (none when session is "").
func guardOf(stamp, session string) adapters.SessionGuard {
	g := adapters.SessionGuard{Sessions: map[string]string{}}
	if session != "" {
		g.Sessions[session] = stamp
	}
	return g
}

func (f *fakePersonReader) SetStamp(s string) { f.stamp.Store(s) }

// SetSession simulates a sign-in on another device bypassing the cache.
func (f *fakePersonReader) SetSession(s string) { f.session.Store(person.SessionID(s)) }

// hybridFixture wires miniredis + HybridCache + fakeReader for tests.
type hybridFixture struct {
	cache  *cache.HybridCache
	stamps *adapters.SecurityStampCache
	reader *fakePersonReader
}

func newHybridFixture(t *testing.T, personID person.ID, initialStamp string) *hybridFixture {
	t.Helper()
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{
		L1MaxItems: 1000,
		L2:         cli,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(hc.Close)
	reader := newFakeReader(personID, initialStamp)
	return &hybridFixture{
		cache:  hc,
		stamps: adapters.NewSecurityStampCache(hc, reader),
		reader: reader,
	}
}

const testStamp1 = "00000000-0000-7000-8000-000000000001"
const testStamp2 = "00000000-0000-7000-8000-000000000002"
const testSession1 = "00000000-0000-7000-8000-0000000000a1"
const testSession2 = "00000000-0000-7000-8000-0000000000a2"

// TestSecurityStampCache_Get_PopulatesFromReaderOnMiss verifies miss
// triggers exactly one reader call and returns the correct value: the stamp and the
// person's current session, in ONE entry (one cache read per request).
func TestSecurityStampCache_Get_PopulatesFromReaderOnMiss(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-1111-7000-8000-000000000001")
	fx := newHybridFixture(t, pid, testStamp1)

	got, err := fx.stamps.Get(t.Context(), pid)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !maps.Equal(got.Sessions, guardOf(testStamp1, testSession1).Sessions) {
		t.Fatalf("guard: got %+v want stamp %q session %q", got, testStamp1, testSession1)
	}
	if calls := fx.reader.calls.Load(); calls != 1 {
		t.Fatalf("reader calls: got %d want 1", calls)
	}
}

// TestSecurityStampCache_Get_AfterWarmup_MutatedSourceReturnsCachedValue
// is the proof-of-cache test: warm → mutate source bypassing facade →
// re-call → assert the PRE-mutation value is returned.
// A "call twice, assert equal" test passes even with no cache; this fails if
// the facade doesn't actually cache.
func TestSecurityStampCache_Get_AfterWarmup_MutatedSourceReturnsCachedValue(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-2222-7000-8000-000000000002")
	fx := newHybridFixture(t, pid, testStamp1)

	// Warm cache.
	if _, err := fx.stamps.Get(t.Context(), pid); err != nil {
		t.Fatalf("Get warmup: %v", err)
	}
	// Mutate source bypassing the facade.
	fx.reader.SetStamp(testStamp2)

	// L2 write completes synchronously; L2 is the safety net even if L1 misses.
	got, err := fx.stamps.Get(t.Context(), pid)
	if err != nil {
		t.Fatalf("Get post-mutation: %v", err)
	}
	if got.Sessions[testSession1] != testStamp1 {
		t.Fatalf("expected cached value %q, got %q (cache layer not actually caching!)",
			testStamp1, got.Sessions[testSession1])
	}
}

// TestSecurityStampCache_Invalidate_BypassesCache verifies that after
// Invalidate, the next Get re-fetches and returns the post-mutation value.
func TestSecurityStampCache_Invalidate_BypassesCache(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-3333-7000-8000-000000000003")
	fx := newHybridFixture(t, pid, testStamp1)

	if _, err := fx.stamps.Get(t.Context(), pid); err != nil {
		t.Fatalf("Get warmup: %v", err)
	}
	fx.reader.SetStamp(testStamp2)
	fx.reader.SetSession(testSession2)
	if err := fx.stamps.Invalidate(t.Context(), pid); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}

	got, err := fx.stamps.Get(t.Context(), pid)
	if err != nil {
		t.Fatalf("Get post-invalidate: %v", err)
	}
	if !maps.Equal(got.Sessions, guardOf(testStamp2, testSession2).Sessions) {
		t.Fatalf("after Invalidate: got %+v want stamp %q session %q (cache still serving stale)",
			got, testStamp2, testSession2)
	}
}

// TestSecurityStampValidator_IsFresh_TrueOnMatch verifies the happy path: the stamp
// is fresh and the token's session is the person's current one.
func TestSecurityStampValidator_IsFresh_TrueOnMatch(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-4444-7000-8000-000000000004")
	fx := newHybridFixture(t, pid, testStamp1)
	v := adapters.NewSecurityStampValidator(fx.stamps)

	fresh, current, err := v.IsFresh(t.Context(), pid.String(), testStamp1, testSession1)
	if err != nil {
		t.Fatalf("IsFresh: %v", err)
	}
	if !fresh || !current {
		t.Fatalf("IsFresh: got fresh=%v current=%v, want both true", fresh, current)
	}
}

// TestSecurityStampValidator_IsFresh_FalseOnStale verifies stale claim
// returns false (caller treats as 401).
func TestSecurityStampValidator_IsFresh_FalseOnStale(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-5555-7000-8000-000000000005")
	fx := newHybridFixture(t, pid, testStamp1)
	v := adapters.NewSecurityStampValidator(fx.stamps)

	fresh, current, err := v.IsFresh(t.Context(), pid.String(), testStamp2, testSession1)
	if err != nil {
		t.Fatalf("IsFresh: %v", err)
	}
	if fresh || !current {
		t.Fatalf("IsFresh on stale claim: got fresh=%v current=%v, want false and true", fresh, current)
	}
}

// One device per login: a token of any session but a current one is neither current nor
// fresh, whatever its stamp; and a token that names no session is never current (fail
// closed), even for a person who never signed in.
func TestSecurityStampValidator_IsFresh_OnlyTheCurrentSessionIsCurrent(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-5555-7000-8000-000000000015")
	fx := newHybridFixture(t, pid, testStamp1)
	v := adapters.NewSecurityStampValidator(fx.stamps)
	for name, claimSession := range map[string]string{"another device's session": testSession2, "no session": ""} {
		fresh, current, err := v.IsFresh(t.Context(), pid.String(), testStamp1, claimSession)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if fresh || current {
			t.Fatalf("%s: got fresh=%v current=%v, want false and false", name, fresh, current)
		}
	}
	fx.reader.SetSession("")
	if err := fx.stamps.Invalidate(t.Context(), pid); err != nil {
		t.Fatal(err)
	}
	if _, current, err := v.IsFresh(t.Context(), pid.String(), testStamp1, ""); err != nil || current {
		t.Fatalf("a person with no session and a token with none: current=%v err=%v, want false", current, err)
	}
}

// One device per LOGIN (ADR 0079 amendment, fix round 1, I1): the person's sessions in two
// companies are both current, each checked against its own login's stamp.
func TestSecurityStampValidator_IsFresh_EachCompanysSessionAgainstItsOwnStamp(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-5555-7000-8000-000000000016")
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{L1MaxItems: 10, L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	two := guardsReader{id: pid, guard: adapters.SessionGuard{Sessions: map[string]string{testSession1: testStamp1, testSession2: testStamp2}}}
	v := adapters.NewSecurityStampValidator(adapters.NewSecurityStampCache(hc, two))
	for _, c := range []struct {
		stamp, session string
		fresh, current bool
	}{
		{testStamp1, testSession1, true, true},
		{testStamp2, testSession2, true, true},
		{testStamp2, testSession1, false, true}, // another company's stamp
	} {
		fresh, current, err := v.IsFresh(t.Context(), pid.String(), c.stamp, c.session)
		if err != nil || fresh != c.fresh || current != c.current {
			t.Fatalf("%+v: fresh=%v current=%v err=%v", c, fresh, current, err)
		}
	}
}

// TestSecurityStampValidator_HoldsSecondFactor_ReadsTheGuardsBit (round 2 item 3): the cached guard also
// says whether the person holds a live second factor, and it survives the cache (L2 is JSON), so the
// scope gate asks a holder for a step-up from the entry the stamp check just read.
func TestSecurityStampValidator_HoldsSecondFactor_ReadsTheGuardsBit(t *testing.T) {
	t.Parallel()
	for _, holds := range []bool{true, false} {
		pid := person.ID("01999999-5555-7000-8000-000000000017")
		store := miniredis.RunT(t)
		cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
		t.Cleanup(func() { _ = cli.Close() })
		hc, err := cache.New(cache.Config{L1MaxItems: 10, L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(hc.Close)
		reader := guardsReader{id: pid, guard: adapters.SessionGuard{Sessions: map[string]string{testSession1: testStamp1}, SecondFactor: holds}}
		v := adapters.NewSecurityStampValidator(adapters.NewSecurityStampCache(hc, reader))
		for _, pass := range []string{"miss", "hit"} {
			held, err := v.HoldsSecondFactor(t.Context(), pid.String())
			if err != nil || held != holds {
				t.Fatalf("holds=%v, %s: held=%v err=%v", holds, pass, held, err)
			}
		}
	}
}

// guardsReader answers one fixed guard.
type guardsReader struct {
	id    person.ID
	guard adapters.SessionGuard
}

func (g guardsReader) GetSessionGuard(_ context.Context, id person.ID) (adapters.SessionGuard, error) {
	if id != g.id {
		return adapters.SessionGuard{}, person.ErrNotFound
	}
	return g.guard, nil
}

// TestSecurityStampValidator_IsFresh_EmptyPersonID_FalseNoLookup verifies
// early-return for empty sub — defense-in-depth against stripped JWT claims.
func TestSecurityStampValidator_IsFresh_EmptyPersonID_FalseNoLookup(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-6666-7000-8000-000000000006")
	fx := newHybridFixture(t, pid, testStamp1)
	v := adapters.NewSecurityStampValidator(fx.stamps)

	fresh, current, err := v.IsFresh(t.Context(), "", testStamp1, testSession1)
	if err != nil {
		t.Fatalf("IsFresh on empty: %v", err)
	}
	if fresh || current {
		t.Fatal("IsFresh on empty PersonID: got true, want false")
	}
	if calls := fx.reader.calls.Load(); calls != 0 {
		t.Fatalf("reader calls on empty: got %d want 0 (early return broken)", calls)
	}
}

// TestSecurityStampValidator_IsFresh_RepoError_PropagatesAsError verifies
// that lookup failures propagate as errors rather than being masked as stale.
func TestSecurityStampValidator_IsFresh_RepoError_PropagatesAsError(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-7777-7000-8000-000000000007")
	fx := newHybridFixture(t, pid, testStamp1)
	fx.reader.missing = true
	v := adapters.NewSecurityStampValidator(fx.stamps)

	_, _, err := v.IsFresh(t.Context(), pid.String(), testStamp1, testSession1)
	if err == nil {
		t.Fatal("IsFresh with missing person: got nil err, want propagated error")
	}
	if !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("IsFresh err: got %v, want wrapping person.ErrNotFound", err)
	}
}

// TestSecurityStampValidator_IsSessionLive pins what ends an impersonation token
// (ADR 0069 D2): the session being ended, expiring, belonging to someone else or
// aiming at another tenant; and that a validator without a store vouches for none.
func TestSecurityStampValidator_IsSessionLive(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-7777-7000-8000-000000000007")
	fx := newHybridFixture(t, pid, testStamp1)
	clock := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return clock })
	v := adapters.NewSecurityStampValidator(fx.stamps).WithImpersonationSessions(store)
	sess, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", "audit: investigating ticket 1", 30*time.Minute, clock)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Put: %v", err)
	}
	live := func(id, op string, tid tenancy.ID) bool {
		t.Helper()
		got, err := v.IsSessionLive(t.Context(), id, op, tid)
		if err != nil {
			t.Fatalf("IsSessionLive: %v", err)
		}
		return got
	}
	if !live(string(sess.ID()), "op-1", tenancy.ID("tenant-1")) {
		t.Error("the operator's own live session must be live")
	}
	if live(string(sess.ID()), "op-2", tenancy.ID("tenant-1")) {
		t.Error("another operator's session must not be live")
	}
	if live(string(sess.ID()), "op-1", tenancy.ID("tenant-2")) {
		t.Error("a session aimed at another tenant must not be live")
	}
	if live("", "op-1", tenancy.ID("tenant-1")) || live("no-such-session", "op-1", tenancy.ID("tenant-1")) {
		t.Error("a missing session must not be live")
	}
	if bare := adapters.NewSecurityStampValidator(fx.stamps); func() bool {
		got, _ := bare.IsSessionLive(t.Context(), string(sess.ID()), "op-1", tenancy.ID("tenant-1"))
		return got
	}() {
		t.Error("a validator without a session store must vouch for nothing")
	}
	clock = clock.Add(31 * time.Minute)
	if live(string(sess.ID()), "op-1", tenancy.ID("tenant-1")) {
		t.Error("an expired session must not be live")
	}
	clock = clock.Add(-31 * time.Minute)
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := store.Remove(t.Context(), sess.ID(), impersonation.EndStampRotated); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if live(string(sess.ID()), "op-1", tenancy.ID("tenant-1")) {
		t.Error("an ended session must not be live")
	}
}

// The per-request cost of the session guard on a warm cache: one L2 read of one
// entry that holds both the stamp and the current session (no second round trip),
// decoded once. Against miniredis this measures the in-process part (client,
// codec, compare); production adds one Redis round trip, the same one the stamp
// check always paid.
func BenchmarkSecurityStampValidator_IsFresh_Warm(b *testing.B) {
	pid := person.ID("01999999-9999-7000-8000-000000000009")
	store := miniredis.RunT(b)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	b.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{L1MaxItems: 1000, L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(hc.Close)
	v := adapters.NewSecurityStampValidator(adapters.NewSecurityStampCache(hc, newFakeReader(pid, testStamp1)))
	if _, _, err := v.IsFresh(b.Context(), pid.String(), testStamp1, testSession1); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if fresh, current, err := v.IsFresh(b.Context(), pid.String(), testStamp1, testSession1); err != nil || !fresh || !current {
			b.Fatalf("fresh=%v current=%v err=%v", fresh, current, err)
		}
	}
}

// failingSessionStore answers every Get with a store failure.
type failingSessionStore struct{ impersonation.Store }

func (failingSessionStore) GetByID(context.Context, impersonation.ID) (impersonation.Session, error) {
	return impersonation.Session{}, errors.New("store unavailable")
}

// A store that cannot answer must never vouch for a session: the validator
// returns (false, err), so the gate answers 401 (fail closed), never "live".
func TestSecurityStampValidator_IsSessionLive_AStoreFailureIsNeverLive(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-7777-7000-8000-000000000008")
	fx := newHybridFixture(t, pid, testStamp1)
	v := adapters.NewSecurityStampValidator(fx.stamps).WithImpersonationSessions(failingSessionStore{})
	got, err := v.IsSessionLive(t.Context(), "some-session", "op-1", tenancy.ID("tenant-1"))
	if err == nil {
		t.Fatal("a store failure was swallowed")
	}
	if got {
		t.Fatal("a store failure vouched for the session")
	}
}

// Review AUD N-2: when the request gate finds an impersonation token dead because its operator's
// stamp rotated or the operator signed in elsewhere, the validator ends the session: it is taken out
// of the store and ended through the ender, with the reason, exactly once (sec1 I3).
func TestSecurityStampValidator_EndSessionTakesItOnceAndSaysWhy(t *testing.T) {
	t.Parallel()
	pid := person.ID("01999999-4444-7000-8000-000000000004")
	fx := newHybridFixture(t, pid, testStamp1)
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return now })
	sess, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), pid.String(), "tenant-1", "diagnostic: legitimate audit reason here", time.Hour, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	_ = store.Add(t.Context(), sess) // arch-test:ignore-err - test fixture setup
	type end struct {
		id     string
		reason impersonation.EndReason
	}
	var ended []end
	v := adapters.NewSecurityStampValidator(fx.stamps).WithImpersonationSessions(store).
		WithSessionEnder(func(ctx context.Context, id string, why impersonation.EndReason) (bool, error) {
			s, err := store.Remove(ctx, impersonation.ID(id), why)
			if err != nil {
				return false, nil
			}
			ended = append(ended, end{string(s.ID()), why})
			return true, nil
		})
	v.EndSession(t.Context(), string(sess.ID()), string(impersonation.EndStampRotated))
	v.EndSession(t.Context(), string(sess.ID()), string(impersonation.EndSignedInElsewhere))
	if len(ended) != 1 || ended[0] != (end{string(sess.ID()), impersonation.EndStampRotated}) {
		t.Fatalf("ended = %+v, want the session once, stamp_rotated", ended)
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("the session is still in the store: %v", err)
	}
}

// The request gate names why it ended a session with plain strings; they must stay the domain's reasons.
func TestAuthnEndReasonsMatchTheDomain(t *testing.T) {
	t.Parallel()
	if authn.EndStampRotated != string(impersonation.EndStampRotated) || authn.EndSignedInElsewhere != string(impersonation.EndSignedInElsewhere) {
		t.Fatal("authn end reasons drifted from impersonation.EndReason")
	}
}

// The gate finds the ender through an inline interface assertion, so a signature drift would fail silently.
var _ authn.SessionValidator = (*adapters.SecurityStampValidator)(nil)
