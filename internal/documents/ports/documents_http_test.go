package ports_test

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

type claimsVerifier struct{ claims *jwt.Claims }

func (v claimsVerifier) Verify(string) (*jwt.Claims, error) { return v.claims, nil }

type aloneTeam struct{}

func (aloneTeam) Subtree(_ context.Context, _ tenancy.ID, membershipID string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: membershipID}}, nil
}

// scopedLoader hides the document from a caller whose scope is not the whole company.
type scopedLoader struct{ fail error }

func (l scopedLoader) Load(_ context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	if l.fail != nil {
		return nil, l.fail
	}
	if !q.Scope.Unrestricted() {
		return nil, printdoc.ErrSourceNotFound
	}
	return sample{}, nil
}

type sample struct{}

func (sample) Meta() printdoc.Meta       { return printdoc.Meta{Number: "INV/24-25/1", SourceVersion: 1} }
func (s sample) Data() printdoc.Picturer { return nil }

type pages struct{ calls *int }

func (p pages) Render(string, printdoc.Picturer, []string) ([]byte, error) {
	*p.calls++
	return []byte("<p>INV/24-25/1"), nil
}

type noLabels struct{}

func (noLabels) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) { return nil, nil }

type routeRig struct {
	app     app.Application
	mux     *http.ServeMux
	layouts *int
}

func newRouteRig(loader printdoc.Loader, permissions ...string) routeRig {
	kinds := kind.Registry{"invoice": {
		Slug: "invoice", Title: "Tax invoice", ReadPermission: "orders.invoices.read",
		LeadScope: leadscope.Perms{ReadAll: "orders.orders.read_all"},
		Template:  "invoice", TemplateVersion: 1,
	}}
	layouts := new(int)
	a := app.Application{Kinds: kinds, LeadTeam: aloneTeam{}}
	loaders := printdoc.Loaders{"invoice": loader}
	files := filetest.NewFakeRepository()
	renditions := renditiontest.NewFakeRepository()
	links := sharelinktest.NewFakeRepository()
	a.Commands.RenderDocument = command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds: kinds, Loaders: loaders, Labels: noLabels{}, Pages: pages{layouts},
		Files: files, Renditions: renditions,
		Now: time.Now, NewID: func() rendition.ID { return rendition.ID(uuid.NewString()) },
		Meter: noop.NewMeterProvider().Meter("test"),
	})
	a.Commands.CreateShareLink = command.NewCreateShareLinkHandler(a.Commands.RenderDocument, links, rigClock,
		func() sharelink.ID { return sharelink.ID(uuid.NewString()) }, rand.Reader)
	a.Commands.RevokeShareLink = command.NewRevokeShareLinkHandler(loaders, links, rigClock)
	a.Queries.ShareLinks = query.NewShareLinksHandler(loaders, links, memberNames{})
	a.Queries.SharedDocument = query.NewSharedDocumentHandler(links, renditions, files)
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.DiscardHandler), a, claimsVerifier{claims: &jwt.Claims{
		TenantID: uuid.NewString(), MembershipID: uuid.NewString(), FamilyID: uuid.NewString(),
		Permissions: permissions, SecurityStamp: "s", RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
	}}, stubStampValidator{})
	return routeRig{mux: mux, layouts: layouts, app: a}
}

func (r routeRig) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func TestDocuments_OutOfScopeIs404AndRendersNothing(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, "orders.invoices.read")
	rec := rig.get(t, "/api/v1/documents/invoice/"+uuid.NewString())

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "document_not_found")
	require.Zero(t, *rig.layouts)
}

func TestDocuments_ServesThePageUnderItsOwnPolicy(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, "orders.invoices.read", "orders.orders.read_all")
	rec := rig.get(t, "/api/v1/documents/invoice/"+uuid.NewString()+"?variant=share")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Equal(t, "default-src 'none'; style-src 'unsafe-inline'; img-src data:", rec.Header().Get("Content-Security-Policy"))
	require.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, "<p>INV/24-25/1", rec.Body.String())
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
		{name: "unknown variant", permissions: all, path: "/api/v1/documents/invoice/" + id + "?variant=x", status: 422, code: "validation_failed"},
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
