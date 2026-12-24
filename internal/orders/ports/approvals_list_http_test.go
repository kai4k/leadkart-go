package ports

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// The requester filter takes member ids in the 8-4-4-4-12 form, lower-cased and folded as
// leadscope.Scope.Narrow compares them; any other spelling is refused.
func TestParseApprovalList_RequesterIDsAreCanonical(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	parse := func(q string) (*httptest.ResponseRecorder, []string, bool) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/orders/approvals?"+q, nil)
		p, ok := parseApprovalList(rec, r, slog.New(slog.DiscardHandler), pagination.Binding{})
		return rec, p.Requesters, ok
	}

	rec, got, ok := parse("requester=" + strings.ToUpper(id) + "&requester=%20" + id)
	require.True(t, ok, rec.Body.String())
	require.Equal(t, []string{id}, got)

	for _, bad := range []string{"{" + id + "}", "urn:uuid:" + id, strings.ReplaceAll(id, "-", ""), "me"} {
		rec, _, ok = parse("requester=" + bad)
		require.False(t, ok, bad)
		require.Equal(t, http.StatusBadRequest, rec.Code, bad)
		require.Contains(t, rec.Body.String(), "invalid_filter", bad)
	}
}
