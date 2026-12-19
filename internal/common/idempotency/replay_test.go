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

// spyStore records what the middleware asks the store to keep.
type spyStore struct {
	idempotency.Store
	bodies *[]string
}

func (s spyStore) Put(ctx context.Context, r idempotency.Record) error {
	*s.bodies = append(*s.bodies, string(r.ResponseBody))
	return s.Store.Put(ctx, r)
}

func TestMiddleware_ReplayFieldsKeepTheSecretOutOfTheStore(t *testing.T) {
	t.Parallel()
	const answer = `{"id":"7","token":"s3cret","path":"/d/s3cret"}`
	cases := []struct {
		name, answer, stored string
	}{
		{"object", answer, `{"id":"7"}`},
		{"not an object", `["s3cret"]`, `{}`},
		{"not json", `s3cret`, `{}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var stored []string
			d := &downstream{calls: &atomic.Int32{}, status: http.StatusCreated, body: c.answer}
			store := spyStore{Store: idempotency.NewInMemoryStore(time.Now), bodies: &stored}
			mw := idempotency.MiddlewareWithOversize(store, time.Now, 0, defaultTestKeyer, quietLog(), nil,
				idempotency.WithReplayFields(map[string][]string{"POST /api/v1/things/{id}/links": {"id"}}))(d.handler())
			commandID := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/things/abc/links", strings.NewReader(`{}`))
				req.Header.Set(idempotency.CommandIDHeader, commandID)
				rec := httptest.NewRecorder()
				mw.ServeHTTP(rec, req)
				return rec
			}

			first, replay := send(), send()

			if first.Body.String() != c.answer {
				t.Errorf("first answer %q, want the handler's", first.Body.String())
			}
			if len(stored) != 1 || stored[0] != c.stored {
				t.Errorf("stored %q, want %q", stored, c.stored)
			}
			if replay.Code != http.StatusCreated || replay.Body.String() != c.stored || replay.Header().Get(idempotency.ReplayHeader) != "true" {
				t.Errorf("replay %d %q, want 201 %q marked as a replay", replay.Code, replay.Body.String(), c.stored)
			}
			if d.calls.Load() != 1 {
				t.Errorf("handler ran %d times, want 1", d.calls.Load())
			}
		})
	}
}
