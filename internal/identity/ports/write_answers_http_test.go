package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app"
)

// ADR 0074: a writer who may not view gets 204 and the record is never read (the zero app would
// panic if it were).
func TestWriteAnswers_AWriterWithoutViewGetsNoBody(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/", nil)
	for name, answer := range map[string]func(w http.ResponseWriter){
		"user":   func(w http.ResponseWriter) { writeUserResult(w, log, r, app.Application{}, "tenant", "member", nil) },
		"role":   func(w http.ResponseWriter) { writeRoleResult(w, log, r, app.Application{}, "tenant", "role", nil) },
		"tenant": func(w http.ResponseWriter) { writeTenantResult(w, log, r, app.Application{}, "tenant", nil) },
	} {
		rec := httptest.NewRecorder()
		answer(rec)
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Errorf("%s: %d %s, want 204 and no body", name, rec.Code, rec.Body)
		}
	}
}
