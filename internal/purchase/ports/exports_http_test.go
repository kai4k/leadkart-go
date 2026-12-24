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

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// The same bad filter answers the same problem from the list and from the export.
func TestPayablesRequest_IsTheListsParser(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Purchase.Payments
	a := app.Application{Now: time.Now, Queries: app.Queries{ListPayables: query.NewListPayablesHandler(nil)}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: []string{p.Read, p.Export}}, stubStampValidator{}, testExporter(), noAsks{})

	call := func(method, target string) (int, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var body struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body.Error
	}
	const list = "/api/v1/purchase/payables"
	for _, q := range []string{"bucket=nope", "missing=nope", "supplier_id=nope", "as_of=2027-13-01"} {
		listCode, listErr := call(http.MethodGet, list+"?"+q)
		exportCode, exportErr := call(http.MethodPost, list+"/export?format=csv&"+q)
		require.Equal(t, http.StatusBadRequest, listCode, q)
		require.Equal(t, listCode, exportCode, q)
		require.Equal(t, listErr, exportErr, q)
	}
}
