package bulkimporthttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The company and the author the tests' caller answers.
const company = tenancy.ID("0190c000-0000-7000-8000-0000000000aa")

var author = bulkimport.Actor{MembershipID: uuid.MustParse("0190c000-0000-7000-8000-0000000000bb")}

func signedIn(context.Context) (tenancy.ID, bulkimport.Actor, bool) { return company, author, true }

func anonymous(context.Context) (tenancy.ID, bulkimport.Actor, bool) {
	return "", bulkimport.Actor{}, false
}

// landing is what one call of the land function under test saw.
type landing struct {
	tid       tenancy.ID
	actor     bulkimport.Actor
	req       bulkimport.LandingRequest[row]
	commandID uuid.UUID
}

// serveChunk sends body to a bulkimporthttp.Handler over caller and land, with the X-Command-Id given ("" for
// none), and answers the response and what land saw (nil when it was not called).
func serveChunk(t *testing.T, caller bulkimporthttp.Caller, landErr error, body, commandID string) (*httptest.ResponseRecorder, *landing) {
	t.Helper()
	rec, seen, _ := serveChunkOn(t, &fakeLimiter{ok: true}, caller, landErr, body, commandID)
	return rec, seen
}

// serveChunkOn is serveChunk over the company budget given; it answers the budget too.
func serveChunkOn(t *testing.T, budget *fakeLimiter, caller bulkimporthttp.Caller, landErr error, body, commandID string) (*httptest.ResponseRecorder, *landing, *fakeLimiter) {
	t.Helper()
	var seen *landing
	h := bulkimporthttp.Handler(slog.New(slog.NewTextHandler(io.Discard, nil)), "import rows", caller, budget,
		func(_ context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[row], cid uuid.UUID) (bulkimport.LandingResult, error) {
			seen = &landing{tid: tid, actor: actor, req: req, commandID: cid}
			if landErr != nil {
				return bulkimport.LandingResult{}, landErr
			}
			return bulkimport.LandingResult{ImportID: req.ImportID, Rows: []bulkimport.Landed{{SourceKey: "K1", State: bulkimport.StateCreated}}}, nil
		})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/purchase/suppliers/bulk", strings.NewReader(body))
	if commandID != "" {
		req.Header.Set(idempotency.CommandIDHeader, commandID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, seen, budget
}

// A request without a company or an author is 401 unauthenticated, before the body is read.
func TestHandler_NoCallerIsUnauthenticated(t *testing.T) {
	t.Parallel()
	rec, seen := serveChunk(t, anonymous, nil, body(t, 1, nil), "")
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "unauthenticated", readProblem(t, rec).Error)
	require.Nil(t, seen)
}

// The chunk lands for the caller's company and author, with the request's command id, and the answer is
// 200 {import_id, results}. A dry run without an import id lands under one Go minted.
func TestHandler_LandsTheChunkForTheCaller(t *testing.T) {
	t.Parallel()
	cid := uuid.New()
	rec, seen := serveChunk(t, signedIn, nil, noImportID(t, nil), cid.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, seen)
	require.Equal(t, company, seen.tid)
	require.Equal(t, author, seen.actor)
	require.Equal(t, cid, seen.commandID)
	require.NotEqual(t, uuid.Nil, seen.req.ImportID)
	var got struct {
		ImportID uuid.UUID           `json:"import_id"`
		Results  []bulkimport.Landed `json:"results"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, seen.req.ImportID, got.ImportID)
	require.Len(t, got.Results, 1)
}

// A body that is not a chunk is the decoder's 400; nothing lands.
func TestHandler_ABadChunkLandsNothing(t *testing.T) {
	t.Parallel()
	rec, seen := serveChunk(t, signedIn, nil, `{"rows":`, "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Nil(t, seen)
}

// The bulk refusals keep their answers (bulkimporthttp.WriteError); any other error is a 500 internal_error
// that names nothing of it.
func TestHandler_AnswersTheLandingsError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"conflict", bulkimport.ErrConflict, http.StatusConflict, bulkimport.ErrCodeConflict},
		{"anything else", errors.New("db down: secret detail"), http.StatusInternalServerError, "internal_error"},
	} {
		rec, _ := serveChunk(t, signedIn, tc.err, body(t, 1, nil), "")
		require.Equal(t, tc.status, rec.Code, tc.name)
		require.Equal(t, tc.code, readProblem(t, rec).Error, tc.name)
		require.NotContains(t, rec.Body.String(), "secret", tc.name)
	}
}

// The port spends the company's bulk budget, one chunk per dry run or commit, after the chunk's start
// is checked: a commit without X-Command-Id is 400 import_command_id_required and spends nothing; a
// spent budget is 429 with Retry-After; neither lands anything (review l0 concern 3).
func TestHandler_SpendsTheCompanyBudgetAfterTheStartCheck(t *testing.T) {
	t.Parallel()
	rec, seen, budget := serveChunkOn(t, &fakeLimiter{ok: true}, signedIn, nil, body(t, 1, nil), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, seen)
	require.Equal(t, []string{"bulk-import:" + company.String()}, budget.keys)

	rec, seen, budget = serveChunkOn(t, &fakeLimiter{ok: true}, signedIn, nil, body(t, 1, map[string]any{"dry_run": false}), "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, bulkimport.ErrCodeCommandIDRequired, readProblem(t, rec).Error)
	require.Nil(t, seen)
	require.Empty(t, budget.keys, "a refused commit spends nothing")

	rec, seen, _ = serveChunkOn(t, &fakeLimiter{ok: false, wait: 2 * time.Second}, signedIn, nil, body(t, 1, nil), "")
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "2", rec.Header().Get("Retry-After"))
	require.Nil(t, seen)
}
