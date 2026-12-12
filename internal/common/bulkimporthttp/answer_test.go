package bulkimporthttp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
)

func TestWriteResults_Is200WithResults(t *testing.T) {
	t.Parallel()
	v := bulkimport.NewVerdicts(2)
	v.Created(0, "m-1")
	v.Created(1, "m-2")
	rec := httptest.NewRecorder()
	bulkimporthttp.WriteResults(rec, v.Results())
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.JSONEq(t, `{"results":[{"index":0,"ok":true,"id":"m-1"},{"index":1,"ok":true,"id":"m-2"}]}`, rec.Body.String())
}

func TestWriteResults_NilIsAnEmptyList(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	bulkimporthttp.WriteResults(rec, nil)
	require.JSONEq(t, `{"results":[]}`, rec.Body.String())
}

func TestWriteError_RefusedIs422WithResults(t *testing.T) {
	t.Parallel()
	v := bulkimport.NewVerdicts(2)
	v.Fail(1, "email", "already_member")
	err := fmt.Errorf("import members: %w", &bulkimport.RefusedError{Results: v.Results()})
	require.ErrorIs(t, err, bulkimport.ErrRefused)

	rec := httptest.NewRecorder()
	require.True(t, bulkimporthttp.WriteError(rec, err))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	var got struct {
		Type    string                 `json:"type"`
		Error   string                 `json:"error"`
		Status  int                    `json:"status"`
		Results []bulkimport.RowResult `json:"results"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "import_chunk_refused", got.Error)
	require.Equal(t, http.StatusUnprocessableEntity, got.Status)
	require.Equal(t, "https://leadkart.api/errors/import_chunk_refused", got.Type)
	require.Len(t, got.Results, 2)
	require.True(t, got.Results[0].OK)
	require.Equal(t, map[string][]string{"email": {"already_member"}}, got.Results[1].Errors)
}

func TestWriteError_RateLimitedIs429WithRetryAfter(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		wait time.Duration
		want string
	}{{1500 * time.Millisecond, "2"}, {2 * time.Second, "2"}, {0, "1"}, {time.Millisecond, "1"}} {
		rec := httptest.NewRecorder()
		err := fmt.Errorf("spend: %w", &bulkimporthttp.RateLimitedError{RetryAfter: tt.wait})
		require.True(t, bulkimporthttp.WriteError(rec, err))
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, tt.want, rec.Header().Get("Retry-After"), tt.wait)
		p := readProblem(t, rec)
		require.Equal(t, "import_rate_limited", p.Error)
		require.Equal(t, http.StatusTooManyRequests, p.Status)
	}
}

func TestWriteError_ConflictIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.True(t, bulkimporthttp.WriteError(rec, fmt.Errorf("commit: %w", bulkimport.ErrConflict)))
	require.Equal(t, http.StatusConflict, rec.Code)
	p := readProblem(t, rec)
	require.Equal(t, "import_conflict", p.Error)
	require.Equal(t, http.StatusConflict, p.Status)
}

func TestWriteError_BodyTooLargeIs413(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.True(t, bulkimporthttp.WriteError(rec, fmt.Errorf("decode: %w", &http.MaxBytesError{Limit: 1 << 20})))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Equal(t, "import_chunk_too_large", readProblem(t, rec).Error)
}

func TestWriteError_OtherErrorsAreTheCallers(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.False(t, bulkimporthttp.WriteError(rec, errors.New("boom")))
	require.False(t, bulkimporthttp.WriteError(rec, nil))
	require.Equal(t, 0, rec.Body.Len())
	require.Empty(t, rec.Header())
}

// A commit without X-Command-Id cannot be replayed or counted once: 400 import_command_id_required,
// the header named in the field errors.
func TestWriteError_CommandIDRequiredIs400(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.True(t, bulkimporthttp.WriteError(rec, fmt.Errorf("import: %w", bulkimport.ErrCommandIDRequired)))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	var p struct {
		Error  string              `json:"error"`
		Status int                 `json:"status"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	require.Equal(t, "import_command_id_required", p.Error)
	require.Equal(t, http.StatusBadRequest, p.Status)
	require.Equal(t, map[string][]string{"X-Command-Id": {"required"}}, p.Errors)
}

// The idempotency middleware's oversize hook: a POST on one of the bulk paths it was given is the
// contract's 413 import_chunk_too_large; any other request is left to the middleware's generic answer.
func TestAnswerOversized_OnlyTheBulkRoutes(t *testing.T) {
	t.Parallel()
	paths := bulkimporthttp.Paths([]bulkimporthttp.Route{
		{Kind: bulkimport.KindUsers, Path: "/api/v1/users/bulk"},
		{Kind: bulkimport.KindSuppliers, Path: "/api/v1/purchase/suppliers/bulk"},
	})
	require.Equal(t, []string{"/api/v1/users/bulk", "/api/v1/purchase/suppliers/bulk"}, paths)
	oversized := bulkimporthttp.AnswerOversized(paths)
	paths[0] = "/api/v1/elsewhere" // the answer keeps its own copy
	for _, tc := range []struct {
		method, path string
		answers      bool
	}{
		{http.MethodPost, "/api/v1/users/bulk", true},
		{http.MethodPut, "/api/v1/users/bulk", false},
		{http.MethodPost, "/api/v1/users", false},
		{http.MethodPost, "/api/v1/users/bulk/x", false},
		{http.MethodPost, "/api/v1/purchase/suppliers/bulk", true},
		{http.MethodPost, "/api/v1/inventory/products/bulk", false},
		{http.MethodPost, "/api/v1/elsewhere", false},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		require.Equal(t, tc.answers, oversized(rec, req), "%s %s", tc.method, tc.path)
		if !tc.answers {
			require.Equal(t, 0, rec.Body.Len(), "%s %s wrote an answer", tc.method, tc.path)
			continue
		}
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.Equal(t, bulkimport.ErrCodeTooLarge, readProblem(t, rec).Error)
	}
}
