package ports

import (
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// I-5: the reports transfer answers a missing reason like the CRM and Tasks bulk transfers do:
// 422 reason_required (ADR 0076 W2), not 400.
func TestHandleTransferReports_RefusesABadBody(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for body, want := range map[string]struct {
		status int
		code   string
	}{
		`{"reason":"  "}`:                          {http.StatusUnprocessableEntity, `"reason_required"`},
		`{"reason":"x","manager_id":"not-a-uuid"}`: {http.StatusBadRequest, `"invalid_manager_id"`},
	} {
		req := httptest.NewRequestWithContext(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), http.MethodPost,
			"/api/v1/users/"+id+"/reports/transfer", strings.NewReader(body))
		req.SetPathValue("userId", id)
		rec := httptest.NewRecorder()
		handleTransferReports(slog.New(slog.DiscardHandler), app.Application{}).ServeHTTP(rec, req)
		if rec.Code != want.status || !strings.Contains(rec.Body.String(), want.code) {
			t.Fatalf("%s: %d %s, want %d %s", body, rec.Code, rec.Body.String(), want.status, want.code)
		}
	}
}
