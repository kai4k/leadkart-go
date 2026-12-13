package ports_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// spyBudget is a company bulk budget that records the keys it was asked to spend and answers ok.
type spyBudget struct {
	ok   bool
	keys []string
}

func (b *spyBudget) Allow(key string) (bool, time.Duration) {
	b.keys = append(b.keys, key)
	return b.ok, 2 * time.Second
}

// The team import spends the company's bulk budget at its port, after the chunk's start is checked
// (review l0 concern 3): a commit without X-Command-Id is 400 and spends nothing; a spent budget is
// 429 with Retry-After, and the command never runs.
func TestImportUsers_SpendsTheCompanyBudgetAfterTheStartCheck(t *testing.T) {
	t.Parallel()
	serve := func(budget *spyBudget, dryRun bool) *httptest.ResponseRecorder {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		mux := http.NewServeMux()
		c := azClaims(permission.IdentityPermissions.Users.Import)
		ports.AddBulkRoutes(mux, logger, app.Application{}, budget, tokenVerifier{"tok": c}, stubStampValidator{})
		body, _ := json.Marshal(map[string]any{"dry_run": dryRun, "import_id": "0190a000-0000-7000-8000-0000000000e1", "file_name": "team.xlsx", "rows": []map[string]string{{"email": "a@example.com"}}})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/bulk", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	budget := &spyBudget{ok: true}
	rec := serve(budget, false)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), bulkimport.ErrCodeCommandIDRequired) {
		t.Fatalf("commit without a command id: %d %s, want 400 %s", rec.Code, rec.Body.String(), bulkimport.ErrCodeCommandIDRequired)
	}
	if len(budget.keys) != 0 {
		t.Fatalf("a refused commit spent %v", budget.keys)
	}

	budget = &spyBudget{ok: false}
	rec = serve(budget, true)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("spent budget: %d Retry-After %q, want 429 2", rec.Code, rec.Header().Get("Retry-After"))
	}
	if want := []string{"bulk-import:" + azTenant}; len(budget.keys) != 1 || budget.keys[0] != want[0] {
		t.Fatalf("budget keys = %v, want %v", budget.keys, want)
	}
}
