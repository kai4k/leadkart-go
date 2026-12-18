package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

type recordingEvictor struct {
	got []person.ID
	err error
}

func (r *recordingEvictor) Invalidate(_ context.Context, id person.ID) error {
	r.got = append(r.got, id)
	return r.err
}

// Round 3, M-F: the hook evicts the named person's cached guard (at once outside a transaction; the
// Postgres wiring runs it inside the unit of work, where it waits for the commit), and a failed eviction never
// panics the write.
func TestGuardEvictionHook_EvictsTheNamedPerson(t *testing.T) {
	t.Parallel()
	ev := &recordingEvictor{}
	adapters.GuardEvictionHook(ev)(t.Context(), "0190a000-0000-7000-8000-0000000000e1")
	if len(ev.got) != 1 || ev.got[0] != "0190a000-0000-7000-8000-0000000000e1" {
		t.Fatalf("evicted %v, want the named person once", ev.got)
	}
	failing := &recordingEvictor{err: errors.New("redis down")}
	adapters.GuardEvictionHook(failing)(t.Context(), "p2")
	if len(failing.got) != 1 {
		t.Fatalf("a failing eviction was not attempted: %v", failing.got)
	}
}
