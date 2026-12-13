// impersonation_inmemory_store.go — process-local [impersonation.Store]
// (ADR 0051, Wave 9.1b). Adequate for single-instance and tests; swap
// to a Redis-backed implementation for multi-replica at composition time.

package adapters

import (
	"context"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

// ImpersonationInMemoryStore is a map-backed [impersonation.Store]. A lookup (GetByID, ListByOperator)
// treats an expired session as gone and changes nothing; the expired session stays until the janitor
// takes it out (ListExpired, then Remove) and writes its end event (review AUD N2-4).
type ImpersonationInMemoryStore struct {
	mu       sync.Mutex
	sessions map[string]impersonation.Session
	now      func() time.Time
}

// NewImpersonationInMemoryStore constructs an empty store. Pass time.Now
// in production or a fixed clock in tests; `now` is required.
func NewImpersonationInMemoryStore(now func() time.Time) *ImpersonationInMemoryStore {
	if now == nil {
		panic("adapters: NewImpersonationInMemoryStore now required")
	}
	return &ImpersonationInMemoryStore{
		sessions: make(map[string]impersonation.Session),
		now:      now,
	}
}

var _ impersonation.Store = (*ImpersonationInMemoryStore)(nil)

// Add satisfies [impersonation.Store].
func (s *ImpersonationInMemoryStore) Add(_ context.Context, sess impersonation.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.ID()] = sess
	return nil
}

// GetByID satisfies [impersonation.Store]: [impersonation.ErrSessionNotFound] for a missing or
// expired session.
func (s *ImpersonationInMemoryStore) GetByID(_ context.Context, id string) (impersonation.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok || sess.IsExpired(s.now()) {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	return sess, nil
}

// Remove satisfies [impersonation.Store]: takes the session out (live or expired) and returns it,
// once.
func (s *ImpersonationInMemoryStore) Remove(_ context.Context, id string) (impersonation.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	delete(s.sessions, id)
	return sess, nil
}

// ListByOperator satisfies [impersonation.Store]: the operator's live sessions; expired ones are
// skipped, not removed.
func (s *ImpersonationInMemoryStore) ListByOperator(_ context.Context, operatorID string) ([]impersonation.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := make([]impersonation.Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if !sess.IsExpired(now) && sess.OperatorID() == operatorID {
			out = append(out, sess)
		}
	}
	return out, nil
}

// ListExpired satisfies [impersonation.Store]: every expired session still in the store.
func (s *ImpersonationInMemoryStore) ListExpired(context.Context) ([]impersonation.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var out []impersonation.Session
	for _, sess := range s.sessions {
		if sess.IsExpired(now) {
			out = append(out, sess)
		}
	}
	return out, nil
}
