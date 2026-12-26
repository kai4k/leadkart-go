package identitytest

import (
	"context"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

// ImpersonationMemoryStore is a map-backed [impersonation.Store] for tests. A lookup (GetByID, ListByOperator)
// treats an expired session as gone and changes nothing; the expired session stays until the janitor
// takes it out (ListExpired, then Remove) and writes its end event (review AUD N2-4). It keeps no
// transaction: a caller's unit of work does not roll it back.
type ImpersonationMemoryStore struct {
	mu       sync.Mutex
	sessions map[impersonation.ID]impersonation.Session
	ended    map[impersonation.ID]bool // the ids ended: kept, as Postgres keeps the row, so an ended session never reopens
	now      func() time.Time
}

// NewImpersonationMemoryStore constructs an empty store reading the time from now (required).
func NewImpersonationMemoryStore(now func() time.Time) *ImpersonationMemoryStore {
	if now == nil {
		panic("identitytest: NewImpersonationMemoryStore now required")
	}
	return &ImpersonationMemoryStore{sessions: make(map[impersonation.ID]impersonation.Session), ended: map[impersonation.ID]bool{}, now: now}
}

var _ impersonation.Store = (*ImpersonationMemoryStore)(nil)

// Add satisfies [impersonation.Store]. Adding a session already held, or already ended, is a no-op, as
// in Postgres.
func (s *ImpersonationMemoryStore) Add(_ context.Context, sess impersonation.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sess.ID()]; !ok && !s.ended[sess.ID()] {
		s.sessions[sess.ID()] = sess
	}
	return nil
}

// GetByID satisfies [impersonation.Store]: [impersonation.ErrSessionNotFound] for a missing or
// expired session.
func (s *ImpersonationMemoryStore) GetByID(_ context.Context, id impersonation.ID) (impersonation.Session, error) {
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
func (s *ImpersonationMemoryStore) Remove(_ context.Context, id impersonation.ID, _ impersonation.EndReason) (impersonation.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	delete(s.sessions, id)
	s.ended[id] = true
	return sess, nil
}

// ListByOperator satisfies [impersonation.Store]: the operator's live sessions; expired ones are
// skipped, not removed.
func (s *ImpersonationMemoryStore) ListByOperator(_ context.Context, operatorID string) ([]impersonation.Session, error) {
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
func (s *ImpersonationMemoryStore) ListExpired(context.Context) ([]impersonation.Session, error) {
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
