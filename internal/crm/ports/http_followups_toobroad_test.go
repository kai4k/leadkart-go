package ports

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/app/query/querytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

// A follow-ups search that names more leads than a read may seek is a 400 search_too_broad, the answer of every search of the lists
// (receipts, payments, leads): the list framework's refusal, never a 422.
func TestHandleListReminders_ASearchOfTooManyLeadsIs400(t *testing.T) {
	t.Parallel()
	names := map[string]string{}
	for range cmdquery.MaxSearchedLeads + 20 {
		names[ids.NewV7().String()] = "Sharma"
	}
	a := app.Application{Queries: app.Queries{ListFollowUps: querytest.FollowUpsWith(remindertest.NewFakeRepository(), pinnedFollowUpNow, nil, querytest.Leads{Names: names}, nil)}}
	claims := h8Claims(uuid.NewString(), true)
	rec := httptest.NewRecorder()
	handleListReminders(silentLog(), a).ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/reminders?name=sharma", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error":"search_too_broad"`) {
		t.Fatalf("%d %s, want 400 search_too_broad", rec.Code, rec.Body.String())
	}
}
