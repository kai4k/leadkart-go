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

// ImpersonationInMemoryStore is a map-backed [impersonation.Store].
// Expired sessions are lazily evicted in GetByID, Remove and ListByOperator, and each eviction is
// reported once to the [ImpersonationInMemoryStore.OnExpired] hook (review AUD N-2: the session's end
// event, reason expired).
type ImpersonationInMemoryStore struct {
	mu        sync.Mutex
	sessions  map[string]impersonation.Session
	now       func() time.Time
	onExpired func(context.Context, impersonation.Session)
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

// OnExpired sets the hook told of every session the store evicts as expired, once each, after the
// store's lock is released. Set it at composition, before the store serves.
func (s *ImpersonationInMemoryStore) OnExpired(hook func(context.Context, impersonation.Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onExpired = hook
}

// expired reports the evicted sessions to the hook, outside the lock.
func (s *ImpersonationInMemoryStore) expired(ctx context.Context, hook func(context.Context, impersonation.Session), gone []impersonation.Session) {
	if hook == nil {
		return
	}
	for _, sess := range gone {
		hook(ctx, sess)
	}
}

// Add satisfies [impersonation.Store].
func (s *ImpersonationInMemoryStore) Add(_ context.Context, sess impersonation.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.ID()] = sess
	return nil
}

// lookup returns the live session id names, evicting it when expired (the eviction is returned for
// the hook). The caller holds the lock.
func (s *ImpersonationInMemoryStore) lookup(id string) (sess impersonation.Session, live bool, gone []impersonation.Session) {
	sess, ok := s.sessions[id]
	if !ok {
		return impersonation.Session{}, false, nil
	}
	if sess.IsExpired(s.now()) {
		delete(s.sessions, id)
		return impersonation.Session{}, false, []impersonation.Session{sess}
	}
	return sess, true, nil
}

// GetByID satisfies [impersonation.Store]. Evicts and returns
// [impersonation.ErrSessionNotFound] for expired sessions.
func (s *ImpersonationInMemoryStore) GetByID(ctx context.Context, id string) (impersonation.Session, error) {
	s.mu.Lock()
	sess, live, gone := s.lookup(id)
	hook := s.onExpired
	s.mu.Unlock()
	s.expired(ctx, hook, gone)
	if !live {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	return sess, nil
}

// Remove satisfies [impersonation.Store]: takes a live session out and returns it, once.
func (s *ImpersonationInMemoryStore) Remove(ctx context.Context, id string) (impersonation.Session, error) {
	s.mu.Lock()
	sess, live, gone := s.lookup(id)
	if live {
		delete(s.sessions, id)
	}
	hook := s.onExpired
	s.mu.Unlock()
	s.expired(ctx, hook, gone)
	if !live {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	return sess, nil
}

// ListByOperator satisfies [impersonation.Store]. Skips and evicts
// expired sessions encountered during iteration.
func (s *ImpersonationInMemoryStore) ListByOperator(ctx context.Context, operatorID string) ([]impersonation.Session, error) {
	s.mu.Lock()
	now := s.now()
	out := make([]impersonation.Session, 0, len(s.sessions))
	var gone []impersonation.Session
	for id, sess := range s.sessions {
		if sess.IsExpired(now) {
			delete(s.sessions, id)
			gone = append(gone, sess)
			continue
		}
		if sess.OperatorID() == operatorID {
			out = append(out, sess)
		}
	}
	hook := s.onExpired
	s.mu.Unlock()
	s.expired(ctx, hook, gone)
	return out, nil
}
