package bulkimporthttp_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

func TestCommandIDOf(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	for _, tc := range []struct {
		header string
		want   uuid.UUID
	}{{id.String(), id}, {"", uuid.Nil}, {"not-a-uuid", uuid.Nil}} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		if tc.header != "" {
			r.Header.Set(idempotency.CommandIDHeader, tc.header)
		}
		if got := bulkimporthttp.CommandIDOf(r); got != tc.want {
			t.Fatalf("CommandIDOf(%q) = %s, want %s", tc.header, got, tc.want)
		}
	}
}
