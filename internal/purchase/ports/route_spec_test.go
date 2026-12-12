package ports_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// permVerifier verifies every token as a member holding exactly perms.
type permVerifier struct{ perms []string }

func (v permVerifier) Verify(string) (*jwt.Claims, error) {
	rank := int(authority.RankAdmin)
	return &jwt.Claims{TenantID: "0193a1b2-0000-7000-8000-0000000000aa", MembershipID: "0193a1b2-0000-7000-8000-0000000000dd",
		SecurityStamp: "s", FamilyID: "f", Permissions: v.perms, Rank: &rank, RegisteredClaims: jwtv5.RegisteredClaims{Subject: "0193a1b2-0000-7000-8000-0000000000ee"}}, nil
}

// The opening payables are a supplier import's second sheet: the route is gated by the suppliers import
// permission (there is no opening-payables permission of its own), and is served only once wired.
func TestPurchaseHTTP_OpeningPayablesBulkNeedsSuppliersImport(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/purchase/opening-payables/bulk"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	wired := app.Application{Commands: app.Commands{ImportOpeningPayables: &command.ImportOpeningPayableRowsHandler{}}}

	unwired := http.NewServeMux()
	ports.AddBulkRoutes(unwired, log, app.Application{}, openBudget{}, stubVerifier{}, stubStampValidator{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, strings.NewReader("{}"))
	_, pattern := unwired.Handler(req)
	require.Empty(t, pattern, "an unwired Purchase serves no such route")

	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"no permission":         {nil, http.StatusForbidden},
		"suppliers manage only": {[]string{permission.IdentityPermissions.Purchase.Suppliers.Manage}, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			ports.AddBulkRoutes(mux, log, wired, openBudget{}, permVerifier{perms: tc.perms}, stubStampValidator{})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer t")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
		})
	}

	mux := http.NewServeMux()
	ports.AddBulkRoutes(mux, log, wired, openBudget{}, permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Suppliers.Import}}, stubStampValidator{})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, "past the gate, the empty chunk is the contract's 400: %s", rec.Body.String())
	require.Contains(t, rec.Body.String(), "import_request_invalid")
}
