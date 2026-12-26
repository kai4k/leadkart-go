package idempotency_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

const moneyPath = "/money"

func requiredChain(store idempotency.Store, next http.Handler) http.Handler {
	return idempotency.MiddlewareWithOversize(store, time.Now, 0, defaultTestKeyer, quietLog(), nil,
		idempotency.WithRequiredCommandID([]string{"POST " + moneyPath},
			func(*http.Request) (string, bool) { return "tenant:t:", true }))(next)
}

func moneyPOST(t *testing.T, commandID string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, moneyPath, strings.NewReader(`{}`))
	if commandID != "" {
		r.Header.Set(idempotency.CommandIDHeader, commandID)
	}
	return r
}

// committedStore answers Committed with false for the first `before` calls, then true: another
// instance booked the command meanwhile.
type committedStore struct {
	idempotency.Store
	before int32
	calls  atomic.Int32
}

func (s *committedStore) Committed(context.Context, string, uuid.UUID) (bool, error) {
	return s.calls.Add(1) > s.before, nil
}

func TestMiddleware_RequiredRoute(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		commandID string
		before    int32
		status    int
		want      int
		wantCode  string
		wantCalls int32
	}{
		{"no command id is refused", "", 100, http.StatusCreated, http.StatusBadRequest, "idempotency.command_id_required", 0},
		{"a first request runs", uuid.NewString(), 100, http.StatusCreated, http.StatusCreated, "", 1},
		{"a committed command does not run again", uuid.NewString(), 0, http.StatusCreated, http.StatusConflict, "idempotency.already_applied", 0},
		{"a failure on what another instance booked is the 409", uuid.NewString(), 1, http.StatusUnprocessableEntity, http.StatusConflict, "idempotency.already_applied", 1},
		{"any other failure is the handler's answer", uuid.NewString(), 100, http.StatusUnprocessableEntity, http.StatusUnprocessableEntity, "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			store := &committedStore{Store: idempotency.NewInMemoryStore(time.Now), before: tc.before}
			d := &downstream{calls: &calls, status: tc.status, body: `{"from":"handler"}`}
			w := httptest.NewRecorder()
			requiredChain(store, d.handler()).ServeHTTP(w, moneyPOST(t, tc.commandID))
			if w.Code != tc.want || calls.Load() != tc.wantCalls {
				t.Fatalf("status %d, handler ran %d times; body %s", w.Code, calls.Load(), w.Body)
			}
			if tc.wantCode != "" && !strings.Contains(w.Body.String(), tc.wantCode) {
				t.Fatalf("body %s, want code %s", w.Body, tc.wantCode)
			}
			if tc.wantCode != "" && strings.Contains(w.Body.String(), "from") {
				t.Fatalf("the handler's answer leaked into the refusal: %s", w.Body)
			}
		})
	}
}

// Without a caller the route answers its own 401; a signed-in caller of no company is refused, never
// run unguarded.
func TestMiddleware_RequiredRouteNeedsATenant(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		signedIn  bool
		commandID string
		want      int
		wantCalls int32
	}{
		"anonymous reaches the route's 401":  {false, "", http.StatusUnauthorized, 1},
		"signed in without a tenant":         {true, uuid.NewString(), http.StatusBadRequest, 0},
		"signed in, no tenant, no id either": {true, "", http.StatusBadRequest, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			d := &downstream{calls: &calls, status: http.StatusUnauthorized, body: `{}`}
			chain := idempotency.MiddlewareWithOversize(idempotency.NewInMemoryStore(time.Now), time.Now, 0, defaultTestKeyer, quietLog(), nil,
				idempotency.WithRequiredCommandID([]string{"POST " + moneyPath},
					func(*http.Request) (string, bool) { return "", tc.signedIn }))(d.handler())
			w := httptest.NewRecorder()
			chain.ServeHTTP(w, moneyPOST(t, tc.commandID))
			if w.Code != tc.want || calls.Load() != tc.wantCalls {
				t.Fatalf("status %d, handler ran %d times; body %s", w.Code, calls.Load(), w.Body)
			}
		})
	}
}
