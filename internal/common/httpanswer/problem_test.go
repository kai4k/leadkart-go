package httpanswer_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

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
