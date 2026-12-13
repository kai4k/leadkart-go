package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

func TestImpersonationInMemoryStore_PutGet_RoundTrip(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	clock := now
	store := adapters.NewImpersonationInMemoryStore(func() time.Time { return clock })
	sess, err := impersonation.NewSession("op-1", "tenant-1",
		"audit: investigating ticket TICKET-1234",
		30*time.Minute, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := store.GetByID(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID() != sess.ID() {
		t.Errorf("ID mismatch: %q vs %q", got.ID(), sess.ID())
	}
}

func TestImpersonationInMemoryStore_Get_ExpiredSession_TreatedAsAbsent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	clock := now
	store := adapters.NewImpersonationInMemoryStore(func() time.Time { return clock })
	sess, err := impersonation.NewSession("op-1", "tenant-1",
		"diagnostic: legitimate audit reason here",
		1*time.Minute, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	_ = store.Add(t.Context(), sess) // arch-test:ignore-err - test fixture setup

	// Advance past expiry.
	clock = now.Add(2 * time.Minute)

	_, err = store.GetByID(t.Context(), sess.ID())
	if !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
}

func TestImpersonationInMemoryStore_RemoveOfAnAbsentSessionIsNotFound(t *testing.T) {
	t.Parallel()
	store := adapters.NewImpersonationInMemoryStore(time.Now)
	if _, err := store.Remove(t.Context(), "non-existent"); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Errorf("Remove of an absent session: %v, want ErrSessionNotFound", err)
	}
}

func TestImpersonationInMemoryStore_ListByOperator_FiltersByOwner(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	store := adapters.NewImpersonationInMemoryStore(func() time.Time { return now })
	mine, _ := impersonation.NewSession("op-1", "tenant-1",
		"audit: investigating ticket TICKET-1", 30*time.Minute, now)
	other, _ := impersonation.NewSession("op-2", "tenant-1",
		"audit: investigating ticket TICKET-2", 30*time.Minute, now)
	_ = store.Add(t.Context(), mine)  // arch-test:ignore-err - test fixture setup
	_ = store.Add(t.Context(), other) // arch-test:ignore-err - test fixture setup

	got, err := store.ListByOperator(t.Context(), "op-1")
	if err != nil {
		t.Fatalf("ListByOperator: %v", err)
	}
	if len(got) != 1 || got[0].ID() != mine.ID() {
		t.Errorf("expected 1 session for op-1, got %v", got)
	}
}

// Review AUD N2-4: a lookup treats an expired session as gone and changes nothing (no read writes);
// the expired session stays listed for the janitor (ListExpired), whose Remove takes it out once.
func TestImpersonationInMemoryStore_ALookupLeavesAnExpiredSessionForTheJanitor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	clock := now
	store := adapters.NewImpersonationInMemoryStore(func() time.Time { return clock })
	var ids []string
	for _, d := range []time.Duration{time.Minute, time.Minute, time.Hour} {
		sess, err := impersonation.NewSession("op-1", "tenant-1", "diagnostic: legitimate audit reason here", d, now)
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		_ = store.Add(t.Context(), sess) // arch-test:ignore-err - test fixture setup
		ids = append(ids, sess.ID())
	}
	clock = now.Add(2 * time.Minute)

	for range 2 {
		if _, err := store.GetByID(t.Context(), ids[0]); !errors.Is(err, impersonation.ErrSessionNotFound) {
			t.Fatalf("GetByID of an expired session: %v", err)
		}
		if left, _ := store.ListByOperator(t.Context(), "op-1"); len(left) != 1 || left[0].ID() != ids[2] {
			t.Fatalf("ListByOperator = %d sessions, want only the live one", len(left))
		}
	}
	expired, err := store.ListExpired(t.Context())
	if err != nil || len(expired) != 2 {
		t.Fatalf("ListExpired = %d, %v; want both expired sessions still there after the lookups", len(expired), err)
	}
	for _, s := range expired {
		if got, err := store.Remove(t.Context(), s.ID()); err != nil || got.ID() != s.ID() {
			t.Fatalf("Remove of an expired session = %v, %v; want it taken", got.ID(), err)
		}
		if _, err := store.Remove(t.Context(), s.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
			t.Fatalf("second Remove: %v, want ErrSessionNotFound", err)
		}
	}
	if left, _ := store.ListExpired(t.Context()); len(left) != 0 {
		t.Fatalf("ListExpired after the takes = %d, want none", len(left))
	}
}

// Remove takes a live session out and hands it back, once: a second Remove finds nothing.
func TestImpersonationInMemoryStore_RemoveTakesItOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	store := adapters.NewImpersonationInMemoryStore(func() time.Time { return now })
	sess, err := impersonation.NewSession("op-1", "tenant-1", "diagnostic: legitimate audit reason here", time.Minute, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	_ = store.Add(t.Context(), sess) // arch-test:ignore-err - test fixture setup
	got, err := store.Remove(t.Context(), sess.ID())
	if err != nil || got.ID() != sess.ID() {
		t.Fatalf("Remove = %v, %v; want the session", got.ID(), err)
	}
	if _, err := store.Remove(t.Context(), sess.ID()); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("second Remove: %v, want ErrSessionNotFound", err)
	}
}
