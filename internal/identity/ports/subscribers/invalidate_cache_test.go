package subscribers_test

import (
	"context"
	"io"
	"log/slog"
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
	h := subscribers.NewInvalidateSecurityStampCache(rec, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	h := subscribers.NewInvalidateSecurityStampCache(rec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid := uuid.New()
	if err := h.HandleSessionEnded(t.Context(), &integrationevents.PersonSessionEndedV1{PersonID: pid, SessionID: uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if len(rec.evicted) != 1 || rec.evicted[0] != person.ID(pid.String()) {
		t.Fatalf("evicted %v, want the person %s once", rec.evicted, pid)
	}
}
