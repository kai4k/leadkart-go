package idempotency_test

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

func TestRouteMatcher(t *testing.T) {
	t.Parallel()
	m := idempotency.NewRouteMatcher([]string{"GET /a/{id}", "GET /a/mine", "POST /a/{id}/b"})
	for name, tc := range map[string]struct{ method, target, want string }{
		"wildcard":                  {"GET", "/a/1", "GET /a/{id}"},
		"a literal beats wildcard":  {"GET", "/a/mine", "GET /a/mine"},
		"HEAD is a GET":             {"HEAD", "/a/1", "GET /a/{id}"},
		"an escaped literal":        {"GET", "/%61/1", "GET /a/{id}"},
		"an escaped slash is value": {"GET", "/a/x%2Fy", "GET /a/{id}"},
		"nested":                    {"POST", "/a/1/b", "POST /a/{id}/b"},
		"another method":            {"POST", "/a/1", ""},
		"an empty wildcard":         {"GET", "/a/", ""},
		"a longer path":             {"GET", "/a/1/c", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, m.Pattern(httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, nil)))
		})
	}
	require.Panics(t, func() { idempotency.NewRouteMatcher([]string{"/no-method"}) })
}
