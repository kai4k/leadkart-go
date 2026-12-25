package ports

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// Every refusal of a purchase has its own answer; an unlisted lead answers as an unknown one, so a company never learns
// what it may not see.
func TestMapRequestPurchaseError_AnswersEachRefusal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"unknown lead":  {command.ErrLeadNotFound, http.StatusNotFound, ErrCodeLeadNotFound},
		"unlisted lead": {platformlead.ErrUnlisted, http.StatusNotFound, ErrCodeLeadNotFound},
		"sold out":      {platformlead.ErrSoldOut, http.StatusConflict, ErrCodeLeadSoldOut},
		"already owned": {platformlead.ErrAlreadyOwned, http.StatusConflict, ErrCodeAlreadyOwned},
		"pending":       {platformlead.ErrPurchasePending, http.StatusConflict, ErrCodePurchasePending},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
			mapRequestPurchaseError(rec, slog.New(slog.DiscardHandler), r, tc.err)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("%v answered %d %s, want %d %s", tc.err, rec.Code, rec.Body.String(), tc.status, tc.code)
			}
		})
	}
}
