package subscribers_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
)

type recordingInvalidator struct{ evicted []person.ID }

func (r *recordingInvalidator) Invalidate(_ context.Context, id person.ID) error {
	r.evicted = append(r.evicted, id)
	return nil
}

// A sign-in (one device at a time) evicts the person's cached session guard: the
// backstop of the repository's own eviction, so the replaced device's token cannot ride
// a refilled entry until the TTL.
func TestInvalidateSecurityStampCache_ASessionStartEvictsThePersonsGuard(t *testing.T) {
	t.Parallel()
	rec := &recordingInvalidator{}
	h := subscribers.NewInvalidateSecurityStampCache(rec)
	pid := uuid.New()
	if err := h.HandleSessionStarted(t.Context(), &integrationevents.PersonSessionStartedV1{PersonID: pid, SessionID: uuid.New(), PreviousSessionID: uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if len(rec.evicted) != 1 || rec.evicted[0] != person.ID(pid.String()) {
		t.Fatalf("evicted %v, want the person %s once", rec.evicted, pid)
	}
}

// A sign-out of the current session evicts the guard too (review PSR-M3), so the
// signed-out token is refused at once rather than at its expiry.
func TestInvalidateSecurityStampCache_ASessionEndEvictsThePersonsGuard(t *testing.T) {
	t.Parallel()
	rec := &recordingInvalidator{}
	h := subscribers.NewInvalidateSecurityStampCache(rec)
	pid := uuid.New()
	if err := h.HandleSessionEnded(t.Context(), &integrationevents.PersonSessionEndedV1{PersonID: pid, SessionID: uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if len(rec.evicted) != 1 || rec.evicted[0] != person.ID(pid.String()) {
		t.Fatalf("evicted %v, want the person %s once", rec.evicted, pid)
	}
}

type failingInvalidator struct {
	recordingInvalidator
	err error
}

func (f *failingInvalidator) Invalidate(_ context.Context, id person.ID) error {
	f.evicted = append(f.evicted, id)
	return f.err
}

// A failed eviction leaves a revoked token accepted, so the event is redelivered: the outbox is
// the durable retry. Both guards of a moved email are tried.
func TestInvalidateSecurityStampCache_AFailedEvictionFailsTheEvent(t *testing.T) {
	t.Parallel()
	down := errors.New("redis down")
	inv := &failingInvalidator{err: down}
	h := subscribers.NewInvalidateSecurityStampCache(inv)
	pid := uuid.New()

	for name, err := range map[string]error{
		"password":  h.HandlePasswordChanged(t.Context(), &integrationevents.PersonPasswordChangedV1{PersonID: pid}),
		"suspended": h.HandleGloballySuspended(t.Context(), &integrationevents.PersonGloballySuspendedV1{PersonID: pid}),
		"email":     h.HandleEmailChanged(t.Context(), &integrationevents.PersonEmailChangedV1{PersonID: pid, MovedToPersonID: uuid.New()}),
		"stamp":     h.HandleSecurityStampRotated(t.Context(), &integrationevents.PersonSecurityStampRotatedV1{PersonID: pid}),
		"started":   h.HandleSessionStarted(t.Context(), &integrationevents.PersonSessionStartedV1{PersonID: pid}),
		"ended":     h.HandleSessionEnded(t.Context(), &integrationevents.PersonSessionEndedV1{PersonID: pid}),
	} {
		if !errors.Is(err, down) {
			t.Errorf("%s: err = %v, want %v", name, err, down)
		}
	}
	if len(inv.evicted) != 7 {
		t.Errorf("evictions tried = %d, want 7", len(inv.evicted))
	}
}
