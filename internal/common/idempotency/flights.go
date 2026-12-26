package idempotency

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// DefaultInFlightWait is how long a request waits for another one that runs the same command id before it answers 409
// idempotency.in_progress: past the BFF's own 10 s abort of a request, so a client that gave up on the first is not
// answered "in progress" for a command that has already finished.
const DefaultInFlightWait = 12 * time.Second

// Option tunes [MiddlewareWithOversize].
type Option func(*settings)

type settings struct {
	inFlightWait time.Duration
	bodyLimits   map[string]int64
	replay       replayFields
	required     RouteMatcher
	commandScope CommandScoper
}

// WithRouteBodyLimits raises the body cap of the named "METHOD /path" routes above [MaxBodyBytes]
// (an upload); every other route keeps it.
func WithRouteBodyLimits(limits map[string]int64) Option {
	return func(s *settings) { s.bodyLimits = limits }
}

// limitOf is the body cap of r.
func (s settings) limitOf(r *http.Request) int64 {
	if limit, ok := s.bodyLimits[r.Method+" "+r.URL.Path]; ok {
		return limit
	}
	return MaxBodyBytes
}

// WithInFlightWait sets how long a second request with the same command id waits for the first (default
// [DefaultInFlightWait]).
func WithInFlightWait(d time.Duration) Option {
	return func(s *settings) {
		if d > 0 {
			s.inFlightWait = d
		}
	}
}

// flightKey names one command: the caller's scope and the command id.
type flightKey struct {
	caller string
	key    uuid.UUID
}

// flight is a command that is running: the hash of its body (a second request with another body is a key reuse) and a
// channel closed when it is done, its answer stored when it had one.
type flight struct {
	hash [32]byte
	done chan struct{}
}

// flights is the middleware's claims on the command ids it is running. A claim is held from before the stored answer is
// read until after the answer is stored, so a second request with the id either waits for the first and reads its
// answer, or finds none stored (the first failed) and runs the command itself: never two answers for one id. The claims
// are in this process; a second process serving the same id is the store's concern.
type flights struct {
	mu      sync.Mutex
	running map[flightKey]*flight
}

func newFlights() *flights { return &flights{running: map[flightKey]*flight{}} }

// claim makes the caller the one that runs k (true), or returns the flight it must wait for (false).
func (f *flights) claim(k flightKey, hash [32]byte) (*flight, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fl, ok := f.running[k]; ok {
		return fl, false
	}
	fl := &flight{hash: hash, done: make(chan struct{})}
	f.running[k] = fl
	return fl, true
}

// release ends the claim fl holds on k and wakes those that wait for it.
func (f *flights) release(k flightKey, fl *flight) {
	f.mu.Lock()
	delete(f.running, k)
	f.mu.Unlock()
	close(fl.done)
}

// waitFor waits for done, up to d or the request's end, and reports whether done was closed.
func waitFor(ctx context.Context, done <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// acquire claims the command id. A request that finds it running waits for that one (never two answers for one id), then
// claims in its turn and reads what the first stored. When it answers itself (another body, still running, client gone) it
// returns false. The claim is held until release, after the answer is stored.
func (f *flights) acquire(w http.ResponseWriter, r *http.Request, k flightKey, hash [32]byte, wait time.Duration) (*flight, bool) {
	fl, leader := f.claim(k, hash)
	for !leader {
		if fl.hash != hash {
			writeJSONError(w, http.StatusUnprocessableEntity, errCodeKeyReuse,
				"X-Command-Id was previously used with a different request body")
			return nil, false
		}
		if !waitFor(r.Context(), fl.done, wait) {
			if r.Context().Err() != nil {
				return nil, false // the client has gone
			}
			w.Header().Set("Retry-After", "1")
			writeJSONError(w, http.StatusConflict, errCodeInProgress,
				"X-Command-Id is still running; ask again with the same id")
			return nil, false
		}
		fl, leader = f.claim(k, hash)
	}
	return fl, true
}
