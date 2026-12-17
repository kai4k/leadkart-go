package ports

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// Round 3, M-C: the company-choice answer carries the post-factor token, so no cache may keep it.
func TestWriteCompanyChoiceRequired_IsNotStored(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	err := &command.CompanyChoiceRequiredError{Choice: command.CompanyChoice{Token: "tok"}}
	if !writeCompanyChoiceRequired(rec, err) {
		t.Fatal("the choice was not answered")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}
