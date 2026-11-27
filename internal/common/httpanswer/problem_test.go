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
	require.Equal(t, `{"type":"https://leadkart.api/errors/validation_failed","title":"Unprocessable Entity","status":422,"detail":"one or more fields are invalid; see errors","error":"validation_failed","message":"one or more fields are invalid; see errors","errors":{"name":["required"]}}`+"\n", rec.Body.String())
}

func TestWriteFieldErrors_UsesTheFixedMessage(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	httpanswer.WriteFieldErrors(rec, http.StatusBadRequest, "invalid_query", map[string][]string{"page_size": {"invalid"}})
	require.Equal(t, `{"type":"https://leadkart.api/errors/invalid_query","title":"Bad Request","status":400,"detail":"`+httpanswer.MessageFieldsInvalid+`","error":"invalid_query","message":"`+httpanswer.MessageFieldsInvalid+`","errors":{"page_size":["invalid"]}}`+"\n", rec.Body.String())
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
