package ports

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImportCaller_NoCompanyIsUnauthenticated(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/inventory/batches/bulk", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	_, _, ok := importCaller(w, r)
	require.False(t, ok)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}
