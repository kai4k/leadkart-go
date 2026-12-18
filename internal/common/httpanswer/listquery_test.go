package httpanswer_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// problemSeq keeps each sealed key of this file unique.
var problemSeq atomic.Int64

// A list query the grammar refused answers 400 with the refusal's own code and detail.
func TestListQueryProblem_AnswersCodeAndDetail(t *testing.T) {
	t.Parallel()
	// A key of its own per run: the seal is process-wide, one instance per key, and -count re-runs this.
	spec := &listquery.ListSpec{Key: fmt.Sprintf("httpanswer.problem_%d", problemSeq.Add(1)), Filters: []string{"due_from", "due_to"}, Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}},
	}}
	require.NoError(t, listquery.Seal(spec))
	_, sortErr := spec.ParseSortQuery(url.Values{"sort": {"nope:asc"}})
	q, _ := url.ParseQuery("due_from=2026-03-01&due_to=2026-02-01")
	_, rangeErr := spec.ParseDateRange(q, "due")
	for _, tc := range []struct {
		err          error
		code, detail string
	}{
		{sortErr, "invalid_sort", "created:desc, name:asc"},
		{rangeErr, "invalid_due_range", "due_to is before due_from"},
		{fmt.Errorf("leads: %w", sortErr), "invalid_sort", "created:desc, name:asc"}, // wrapped by the caller
	} {
		rec := httptest.NewRecorder()
		require.True(t, httpanswer.ListQueryProblem(rec, tc.err))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.JSONEq(t, `{"type":"https://leadkart.api/errors/`+tc.code+`","title":"Bad Request","status":400,"detail":"`+tc.detail+`","error":"`+tc.code+`","message":"`+tc.detail+`"}`, rec.Body.String())
	}
}

// A cursor this list did not issue (another sort, before the deploy, tampered) answers 400
// invalid_cursor: the web restarts the list from its first page.
func TestListQueryProblem_CursorIsInvalidCursor(t *testing.T) {
	t.Parallel()
	_, err := pagination.DecodeFor("not!!base64", pagination.BindPlatform("httpanswer.test"), "name:asc", pagination.ValueText)
	rec := httptest.NewRecorder()
	require.True(t, httpanswer.ListQueryProblem(rec, err))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_cursor"`)
	require.Equal(t, "invalid_cursor", httpanswer.ErrCodeInvalidCursor)
}

// Anything else is not a list-query refusal: nothing is written and the caller answers it (500).
// ErrCursorTooLong (Encode refusing a text over the cap), ErrSpecNotRegistered (a list parsed through a
// spec that is not the registered one) and ErrUndeclaredFilter (a parser asked for a key its spec does
// not declare) are the server's fault, never the client's 400.
func TestListQueryProblem_OtherErrorsAreNotMine(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nil, errors.New("connection reset"), pagination.ErrInvalidPageSize, pagination.ErrCursorTooLong,
		listquery.ErrSpecNotRegistered, fmt.Errorf("leads: %w", listquery.Sealed(&listquery.ListSpec{Key: "httpanswer.unsealed"})),
		listquery.ErrUndeclaredFilter,
	} {
		rec := httptest.NewRecorder()
		require.False(t, httpanswer.ListQueryProblem(rec, err))
		require.Equal(t, http.StatusOK, rec.Code) // untouched recorder
		require.Empty(t, rec.Body.String())
	}
}
