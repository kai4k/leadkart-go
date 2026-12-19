package ports_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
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
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

type pages struct{}

func (pages) Render(string, printdoc.Picturer, string) (printdoc.Page, error) {
	return printdoc.Page{}, nil
}

type printer struct {
	calls int
	down  bool
}

func (p *printer) Convert(context.Context, printdoc.Page) ([]byte, error) {
	p.calls++
	if p.down {
		return nil, printdoc.ErrRendererUnavailable
	}
	return []byte("%PDF-1"), nil
}

func (*printer) Merge(context.Context, [][]byte) ([]byte, error) { return []byte("%PDF-m"), nil }

type archive struct{ objects map[string][]byte }

func (a archive) Put(_ context.Context, key string, b []byte, _ string) error {
	a.objects[key] = b
	return nil
}

func (a archive) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	b := a.objects[key]
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

type noLabels struct{}

func (noLabels) CopyLabels(context.Context, tenant.ID, kind.Slug) ([]string, error) { return nil, nil }

type routeRig struct {
	app     app.Application
	mux     *http.ServeMux
	printer *printer
}

func newRouteRig(loader printdoc.Loader, permissions ...string) routeRig {
	kinds := kind.Registry{"invoice": {
		Slug: "invoice", Title: "Tax invoice", ReadPermission: "orders.invoices.read",
		LeadScope: leadscope.Perms{ReadAll: "orders.orders.read_all"},
		Template:  "invoice", TemplateVersion: 1,
	}}
	p := &printer{}
	a := app.Application{Kinds: kinds, LeadTeam: aloneTeam{}}
	loaders := printdoc.Loaders{"invoice": loader}
	store := archive{objects: map[string][]byte{}}
	renditions := renditiontest.NewFakeRepository()
	links := sharelinktest.NewFakeRepository()
	a.Commands.RenderDocument = command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds: kinds, Loaders: loaders, Labels: noLabels{}, Pages: pages{},
		Renderer: p, Store: store, Renditions: renditions,
		Now: time.Now, NewID: func() rendition.ID { return rendition.ID(uuid.NewString()) },
		Meter: noop.NewMeterProvider().Meter("test"),
	})
	a.Commands.CreateShareLink = command.NewCreateShareLinkHandler(a.Commands.RenderDocument, links, rigClock,
		func() sharelink.ID { return sharelink.ID(uuid.NewString()) }, rand.Reader)
	a.Commands.RevokeShareLink = command.NewRevokeShareLinkHandler(loaders, links, rigClock)
	a.Queries.ShareLinks = query.NewShareLinksHandler(loaders, links, memberNames{})
	a.Queries.SharedDocument = query.NewSharedDocumentHandler(links, renditions, store)
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.DiscardHandler), a, claimsVerifier{claims: &jwt.Claims{
		TenantID: uuid.NewString(), MembershipID: uuid.NewString(), FamilyID: uuid.NewString(),
		Permissions: permissions, SecurityStamp: "s", RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
	}}, stubStampValidator{})
	return routeRig{mux: mux, printer: p, app: a}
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
	require.Zero(t, rig.printer.calls)
}

func TestDocuments_ServesThePDFAsAFile(t *testing.T) {
	t.Parallel()

	rig := newRouteRig(scopedLoader{}, "orders.invoices.read", "orders.orders.read_all")
	rec := rig.get(t, "/api/v1/documents/invoice/"+uuid.NewString()+"?disposition=attachment&variant=share")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/pdf", rec.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="INV-24-25-1.pdf"`, rec.Header().Get("Content-Disposition"))
	require.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, "6", rec.Header().Get("Content-Length"))
	require.Equal(t, "%PDF-1", rec.Body.String())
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
		{name: "unknown disposition", permissions: all, path: "/api/v1/documents/invoice/" + id + "?disposition=x", status: 422, code: "validation_failed"},
		{
			name: "not ready", loader: scopedLoader{fail: printdoc.ErrSourceNotReady}, permissions: all,
			path: "/api/v1/documents/invoice/" + id, status: 409, code: "document_not_ready",
		},
		{
			name: "renderer down", loader: scopedLoader{fail: printdoc.ErrRendererUnavailable}, permissions: all,
			path: "/api/v1/documents/invoice/" + id, status: 503, code: "renderer_unavailable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := newRouteRig(tc.loader, tc.permissions...).get(t, tc.path)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.code)
			if tc.status == http.StatusServiceUnavailable {
				require.Equal(t, "5", rec.Header().Get("Retry-After"))
			}
		})
	}
}
