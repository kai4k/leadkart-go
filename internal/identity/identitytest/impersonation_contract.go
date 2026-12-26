package identitytest

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

// Clock is a settable test clock, safe for concurrent use.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock is a clock standing at start.
func NewClock(start time.Time) *Clock { return &Clock{now: start} }

// Now is the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// storeCase is one case of the store contract: a fresh store over the shared clock.
type storeCase struct {
	name string
	run  func(t *testing.T, store impersonation.Store, at *Clock)
}

// ImpersonationStoreContract is the behaviour every [impersonation.Store] shares, one subtest a case.
// newStore returns a store reading the time from now, a test clock that starts at start and that the
// cases move. A store may hold rows of earlier cases (the Postgres one does), so each case uses its own
// operator and checks only its own sessions. Cases run one after another.
func ImpersonationStoreContract(t *testing.T, start time.Time, newStore func(now func() time.Time) impersonation.Store) {
	t.Helper()
	at := NewClock(start)
	for _, c := range []storeCase{
		{"add then get gives every field back", addThenGet},
		{"a missing session is not found", missingIsNotFound},
		{"an expired session is absent to a lookup and left for the janitor", expiredIsLeftForTheJanitor},
		{"remove takes a session out once", removeOnce},
		{"of two concurrent removes one wins", concurrentRemovesOneWins},
		{"list by operator gives the operator's live sessions only", listByOperatorLiveOnly},
		{"a session added again stays as it is", addAgainIsANoOp},
		{"an ended session never reopens", endedNeverReopens},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, newStore(at.Now), at) }) // arch-test:serial — the cases move one shared clock
	}
}

// openSession adds a session of operator lasting d, flagged Super Admin.
func openSession(t *testing.T, store impersonation.Store, at *Clock, operator string, d time.Duration) impersonation.Session {
	t.Helper()
	sess, err := impersonation.NewSession(impersonation.ID(uuid.NewString()), operator, uuid.NewString(), "contract ticket 4242 for a test", d, at.Now())
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	sess = sess.WithOperatorSuperUser(true)
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Add: %v", err)
	}
	return sess
}

func addThenGet(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	sess := openSession(t, store, at, uuid.NewString(), time.Hour)
	got, err := store.GetByID(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	same := got.ID() == sess.ID() && got.OperatorID() == sess.OperatorID() && got.TargetTenantID() == sess.TargetTenantID() &&
		got.Reason() == sess.Reason() && got.CreatedAt().Equal(sess.CreatedAt()) && got.ExpiresAt().Equal(sess.ExpiresAt())
	if !same || !got.OperatorIsSuperUser() {
		t.Fatalf("GetByID = %+v, want %+v", got, sess)
	}
}

func missingIsNotFound(t *testing.T, store impersonation.Store, _ *Clock) {
	t.Helper()
	if _, err := store.GetByID(t.Context(), impersonation.ID(uuid.NewString())); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("GetByID of a missing session: %v, want ErrSessionNotFound", err)
	}
	if _, err := store.Remove(t.Context(), impersonation.ID(uuid.NewString()), impersonation.EndedByOperator); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("Remove of a missing session: %v, want ErrSessionNotFound", err)
	}
}

func expiredIsLeftForTheJanitor(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	operator := uuid.NewString()
	sess := openSession(t, store, at, operator, time.Minute)
	at.Advance(time.Minute)
	if _, err := store.GetByID(t.Context(), sess.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("GetByID of an expired session: %v, want ErrSessionNotFound", err)
	}
	if got, err := store.ListByOperator(t.Context(), operator); err != nil || len(got) != 0 {
		t.Fatalf("ListByOperator after expiry = %v, %v; want none", got, err)
	}
	if !listsExpired(t, store, sess.ID()) {
		t.Fatalf("ListExpired does not hold the expired session %s: a lookup took it out", sess.ID())
	}
	taken, err := store.Remove(t.Context(), sess.ID(), impersonation.EndExpired)
	if err != nil || taken.ID() != sess.ID() || !taken.OperatorIsSuperUser() {
		t.Fatalf("Remove of the expired session = %v, %v", taken, err)
	}
	if listsExpired(t, store, sess.ID()) {
		t.Fatal("ListExpired still holds a session the janitor ended")
	}
}

func removeOnce(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	sess := openSession(t, store, at, uuid.NewString(), time.Hour)
	if _, err := store.Remove(t.Context(), sess.ID(), impersonation.EndedByOperator); err != nil {
		t.Fatalf("first Remove: %v", err)
	}
	if _, err := store.Remove(t.Context(), sess.ID(), impersonation.EndedByOperator); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("second Remove: %v, want ErrSessionNotFound", err)
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("GetByID after Remove: %v, want ErrSessionNotFound", err)
	}
}

func concurrentRemovesOneWins(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	sess := openSession(t, store, at, uuid.NewString(), time.Hour)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { _, errs[i] = store.Remove(t.Context(), sess.ID(), impersonation.EndStampRotated) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, impersonation.ErrSessionNotFound):
			t.Fatalf("concurrent Remove: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d concurrent removes won, want 1", won)
	}
}

func listByOperatorLiveOnly(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	operator := uuid.NewString()
	live := openSession(t, store, at, operator, time.Hour)
	short := openSession(t, store, at, operator, time.Minute)
	openSession(t, store, at, uuid.NewString(), time.Hour) // another operator's
	ended := openSession(t, store, at, operator, time.Hour)
	if _, err := store.Remove(t.Context(), ended.ID(), impersonation.EndedByOperator); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	at.Advance(time.Minute)
	got, err := store.ListByOperator(t.Context(), operator)
	if err != nil {
		t.Fatalf("ListByOperator: %v", err)
	}
	if len(got) != 1 || got[0].ID() != live.ID() {
		t.Fatalf("ListByOperator = %v, want only %s (not the expired %s nor the ended %s)", got, live.ID(), short.ID(), ended.ID())
	}
}

func addAgainIsANoOp(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	sess := openSession(t, store, at, uuid.NewString(), time.Hour)
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Add again: %v", err)
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); err != nil {
		t.Fatalf("GetByID: %v", err)
	}
}

// listsExpired reports whether ListExpired holds the session id.
func listsExpired(t *testing.T, store impersonation.Store, id impersonation.ID) bool {
	t.Helper()
	expired, err := store.ListExpired(t.Context())
	if err != nil {
		t.Fatalf("ListExpired: %v", err)
	}
	for _, s := range expired {
		if s.ID() == id {
			return true
		}
	}
	return false
}

// endedNeverReopens: adding an ended session again leaves it ended (review sec1 I3): Postgres keeps the
// ended row and its insert does nothing on the key, so the memory store must refuse it too.
func endedNeverReopens(t *testing.T, store impersonation.Store, at *Clock) {
	t.Helper()
	sess := openSession(t, store, at, uuid.NewString(), time.Hour)
	if _, err := store.Remove(t.Context(), sess.ID(), impersonation.EndedByOperator); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Add of the ended session: %v", err)
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("an ended session reopened: %v, want ErrSessionNotFound", err)
	}
	if _, err := store.Remove(t.Context(), sess.ID(), impersonation.EndedByOperator); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("an ended session ended again: %v, want ErrSessionNotFound", err)
	}
}
