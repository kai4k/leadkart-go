package httpanswer_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// Review FG-M4: the field-level refusal (RFC 9457 errors extension) and the page-size refusal are
// written once, in the same body every module's own copy wrote.
func TestWriteFieldProblem(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	httpanswer.WriteFieldProblem(rec, http.StatusUnprocessableEntity, "validation_failed", "one or more fields are invalid; see errors",
		map[string][]string{"name": {"required"}})
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.JSONEq(t, `{"type":"https://leadkart.api/errors/validation_failed","title":"Unprocessable Entity","status":422,"detail":"one or more fields are invalid; see errors","error":"validation_failed","message":"one or more fields are invalid; see errors","errors":{"name":["required"]}}`, rec.Body.String())
}

func TestWriteFieldErrors_UsesTheFixedMessage(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	httpanswer.WriteFieldErrors(rec, http.StatusBadRequest, "invalid_query", map[string][]string{"page_size": {"invalid"}})
	require.JSONEq(t, `{"type":"https://leadkart.api/errors/invalid_query","title":"Bad Request","status":400,"detail":"`+httpanswer.MessageFieldsInvalid+`","error":"invalid_query","message":"`+httpanswer.MessageFieldsInvalid+`","errors":{"page_size":["invalid"]}}`, rec.Body.String())
}

func TestProblemType(t *testing.T) {
	t.Parallel()
	require.Equal(t, "https://leadkart.api/errors/role_in_use", httpanswer.ProblemType("role_in_use"))
}

func TestPageSize(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		raw    string
		want   int
		ok     bool
		status int
	}{
		{"", 0, true, http.StatusOK}, {"25", 25, true, http.StatusOK}, {" 7 ", 7, true, http.StatusOK},
		{"0", 0, false, http.StatusBadRequest}, {"-3", 0, false, http.StatusBadRequest}, {"abc", 0, false, http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		got, ok := httpanswer.PageSize(rec, tt.raw)
		require.Equal(t, tt.want, got, tt.raw)
		require.Equal(t, tt.ok, ok, tt.raw)
		require.Equal(t, tt.status, rec.Code, tt.raw)
		if !tt.ok {
			require.Contains(t, rec.Body.String(), `"error":"invalid_page_size"`, tt.raw)
		}
	}
}

// The one problem body (review RG1-M8): the shape every module's own copy writes today, so a
// module moving onto it changes nothing on the wire.
func TestWriteProblem(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, code, message, want string
		status                    int
	}{
		{"with a message", "invalid_kind", "kind must be owner", `{"type":"https://leadkart.api/errors/invalid_kind","title":"Bad Request","status":400,"detail":"kind must be owner","error":"invalid_kind","message":"kind must be owner"}` + "\n", http.StatusBadRequest},
		{"without a message", "internal_error", "", `{"type":"https://leadkart.api/errors/internal_error","title":"Internal Server Error","status":500,"error":"internal_error"}` + "\n", http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			httpanswer.WriteProblem(rec, tt.status, tt.code, tt.message)
			require.Equal(t, tt.status, rec.Code)
			require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
			require.Equal(t, tt.want, rec.Body.String())
		})
	}
}

// The one query-id rule of a list filter (apply credit 2 T14: the orders and purchase credit-application lists answer
// alike): blank is no filter, an id is read canonical, anything else is 400 invalid_id naming the parameter.
func TestQueryID(t *testing.T) {
	t.Parallel()
	const id = "0193b4b2-7c1d-7a3e-9f00-1234567890ab"
	for _, tt := range []struct {
		raw, want string
		ok        bool
		status    int
	}{
		{"", "", true, http.StatusOK}, {id, id, true, http.StatusOK}, {"0193B4B2-7C1D-7A3E-9F00-1234567890AB", id, true, http.StatusOK},
		{"not-a-uuid", "", false, http.StatusBadRequest}, {" " + id, "", false, http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		got, ok := httpanswer.QueryID(rec, "party_id", tt.raw)
		require.Equal(t, tt.want, got, tt.raw)
		require.Equal(t, tt.ok, ok, tt.raw)
		require.Equal(t, tt.status, rec.Code, tt.raw)
		if !tt.ok {
			require.JSONEq(t, `{"type":"https://leadkart.api/errors/invalid_id","title":"Bad Request","status":400,"detail":"party_id must be a UUID",
				"error":"invalid_id","message":"party_id must be a UUID"}`, rec.Body.String(), tt.raw)
		}
	}
}

// A path id by the same rule: read canonical, anything else (blank included: a path names one record) is 400 invalid_id
// naming the value.
func TestPathID(t *testing.T) {
	t.Parallel()
	const id = "0193b4b2-7c1d-7a3e-9f00-1234567890ab"
	for _, tt := range []struct {
		raw, want string
		ok        bool
	}{
		{id, id, true}, {"0193B4B2-7C1D-7A3E-9F00-1234567890AB", id, true}, {"not-a-uuid", "", false}, {"", "", false},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.SetPathValue("applicationId", tt.raw)
		got, ok := httpanswer.PathID(rec, r, "applicationId")
		require.Equal(t, tt.want, got, tt.raw)
		require.Equal(t, tt.ok, ok, tt.raw)
		if !tt.ok {
			require.Equal(t, http.StatusBadRequest, rec.Code, tt.raw)
			require.JSONEq(t, `{"type":"https://leadkart.api/errors/invalid_id","title":"Bad Request","status":400,"detail":"applicationId must be a UUID",
				"error":"invalid_id","message":"applicationId must be a UUID"}`, rec.Body.String(), tt.raw)
		}
	}
}
