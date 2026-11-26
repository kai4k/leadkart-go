package ports

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
)

// I-5: the reports transfer answers a missing reason like the CRM and Tasks bulk transfers do:
// 422 reason_required (ADR 0076 W2), not 400.
func TestHandleTransferReports_BlankReasonIs422(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	req := httptest.NewRequestWithContext(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), http.MethodPost,
		"/api/v1/users/"+id+"/reports/transfer", strings.NewReader(`{"reason":"  "}`))
	req.SetPathValue("userId", id)
	rec := httptest.NewRecorder()
	handleTransferReports(slog.New(slog.DiscardHandler), app.Application{}).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"reason_required"`) {
		t.Fatalf("%d %s, want 422 reason_required", rec.Code, rec.Body.String())
	}
}
