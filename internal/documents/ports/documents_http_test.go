package ports_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

type archive struct {
	app.ObjectStore
	objects map[string][]byte
}

func (a archive) Put(_ context.Context, key string, b []byte, _ string) error {
	a.objects[key] = b
	return nil
}

func (a archive) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	b := a.objects[key]
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

type claimsVerifier struct{ claims *jwt.Claims }

func (v claimsVerifier) Verify(string) (*jwt.Claims, error) { return v.claims, nil }

type aloneTeam struct{}

func (aloneTeam) Subtree(_ context.Context, _ tenancy.ID, membershipID string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: membershipID}}, nil
}

// scopedLoader hides the document from a caller whose scope is not the whole company.
type scopedLoader struct{ fail error }

func (l scopedLoader) Load(_ context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	if l.fail != nil {
		return nil, l.fail
	}
	if !q.Scope.Unrestricted() {
		return nil, printdoc.ErrSourceNotFound
	}
	return &printdoc.Sheet{Meta: printdoc.Meta{Number: "INV/24-25/1"}}, nil
}

type noLabels struct{}

func (noLabels) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) { return nil, nil }

type routeRig struct {
	app app.Application
	mux *http.ServeMux
}

func newRouteRig(loader printdoc.Loader, permissions ...string) routeRig {
	a := app.New(app.Deps{
		Kinds: kind.Registry{"invoice": {
			Slug: "invoice", Title: "Tax invoice", ReadPermission: "orders.invoices.read",
			LeadScope: leadscope.Perms{ReadAll: "orders.orders.read_all"}, LayoutVersion: 1,
		}},
		Loaders: printdoc.Loaders{"invoice": loader}, Labels: noLabels{}, LeadTeam: aloneTeam{},
		Files: filetest.NewFakeRepository(), Store: archive{objects: map[string][]byte{}}, ShareLinks: sharelinktest.NewFakeRepository(),
		Names: memberNames{}, Now: rigClock,
	})
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.DiscardHandler), a, claimsVerifier{claims: &jwt.Claims{
		TenantID: uuid.NewString(), MembershipID: uuid.NewString(), FamilyID: uuid.NewString(),
		Permissions: permissions, SecurityStamp: "s", RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
	}}, stubStampValidator{})
	return routeRig{mux: mux, app: a}
}

func (r routeRig) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func TestDocuments_OutOfScopeIs404(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, "orders.invoices.read")
	rec := rig.get(t, "/api/v1/documents/invoice/"+uuid.NewString())

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "document_not_found")
}

func TestDocuments_ServesThePrintData(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, "orders.invoices.read", "orders.orders.read_all")
	rec := rig.get(t, "/api/v1/documents/invoice/"+uuid.NewString())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	require.Contains(t, rec.Body.String(), `"number":"INV/24-25/1"`)
	require.Contains(t, rec.Body.String(), `"layout_version":1`)
}

func TestDocuments_Refusals(t *testing.T) {
	t.Parallel()

	id := uuid.NewString()
	all := []string{"orders.invoices.read", "orders.orders.read_all"}
	cases := []struct {
		name        string
		loader      scopedLoader
		permissions []string
		path        string
		status      int
		code        string
	}{
		{name: "unknown kind", permissions: all, path: "/api/v1/documents/poem/" + id, status: 404, code: "document_not_found"},
		{name: "no read permission", permissions: all[1:], path: "/api/v1/documents/invoice/" + id, status: 403, code: "forbidden"},
		{name: "not a uuid", permissions: all, path: "/api/v1/documents/invoice/7", status: 400, code: "invalid_id"},
		{
			name: "not ready", loader: scopedLoader{fail: printdoc.ErrSourceNotReady}, permissions: all,
			path: "/api/v1/documents/invoice/" + id, status: 409, code: "document_not_ready",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := newRouteRig(tc.loader, tc.permissions...).get(t, tc.path)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.code)
		})
	}
}
