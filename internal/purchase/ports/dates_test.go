package ports

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app"
)

// PUR-M6 / PUR-M3: a document date after the business day (the policy's default offset, IST) is refused;
// late on 30 Nov UTC is already 1 Dec in India, so 1 Dec passes.
func TestNotAfterToday(t *testing.T) {
	t.Parallel()
	s := server{a: app.Application{Now: func() time.Time { return time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC) }}}
	rec := httptest.NewRecorder()
	require.True(t, s.notAfterToday(rec, "received_on", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)))
	rec = httptest.NewRecorder()
	require.False(t, s.notAfterToday(rec, "received_on", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Body.String(), errCodeDateInFuture)
}
