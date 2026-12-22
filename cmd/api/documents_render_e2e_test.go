//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const sampleSlug kind.Slug = "test-sample"

// hiddenSource is the document the test kind's loader keeps from every caller.
const hiddenSource = "0190f1e2-0000-7000-8000-00000000dead"

// sampleDocuments is the loader, the page layout and the labels of the test kind.
type sampleDocuments struct{}

func (sampleDocuments) Load(_ context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	if q.SourceID == hiddenSource {
		return nil, printdoc.ErrSourceNotFound
	}
	return sampleDocument{number: q.SourceID}, nil
}

func (sampleDocuments) Render(string, printdoc.Picturer, string) (printdoc.Page, error) {
	return printdoc.Page{Index: []byte("<html></html>"), Header: []byte("<html></html>"), Footer: []byte("<html></html>")}, nil
}

func (sampleDocuments) CopyLabels(context.Context, tenant.ID, kind.Slug) ([]string, error) {
	return nil, nil
}

type sampleDocument struct{ number string }

func (d sampleDocument) Meta() printdoc.Meta {
	return printdoc.Meta{Title: "Sample", Number: "S/" + d.number}
}

func (d sampleDocument) Data() printdoc.Picturer { return d }

func (sampleDocument) Pictures() map[string][]byte { return nil }

// printFixture is the whole server over the test kind, and the switch that takes its renderer down.
type printFixture struct {
	e2eFixture
	owner registeredTenant
	down  *atomic.Bool
	pool  *pgxpool.Pool
	// Close stops the server once every request is done.
	Close func()
}

func newPrintFixture(t *testing.T) printFixture {
	t.Helper()
	return newPrintFixtureObserved(t, silentLogger())
}

// newPrintFixtureObserved is newPrintFixture logging to log, its handler traced as opts say.
func newPrintFixtureObserved(t *testing.T, log *slog.Logger, opts ...otelhttp.Option) printFixture {
	t.Helper()
	var down atomic.Bool
	renderer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("%PDF-1.7 sample"))
	}))
	t.Cleanup(renderer.Close)

	pool := startWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := wireIdentity(newHostDeps(pool, newTestHybridCache(t), nil, time.Now), cfg)
	require.NoError(t, err)
	mw, err := buildPublicChain(cfg, log, idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	require.NoError(t, err)
	deps := depsOf(pool, time.Now)
	documents := documentsapp.New(documentsapp.Deps{
		Files:      adapters.NewFileRepository(deps.Tx),
		Renditions: adapters.NewRenditionRepository(deps.Tx),
		ShareLinks: adapters.NewShareLinkRepository(deps.Tx),
		Names:      bridges.NewMemberNames(deps.Tx),
		Store:      &memoryObjects{objects: map[string][]byte{}},
		Renderer:   adapters.NewGotenberg(renderer.URL, 5*time.Second, adapters.NewRendererClient()),
		Pages:      sampleDocuments{},
		Kinds: kind.Registry{sampleSlug: {
			Slug: sampleSlug, Title: "Sample", ReadPermission: "orders.invoices.read",
			Template: "sample", TemplateVersion: 1,
		}},
		Loaders:     printdoc.Loaders{sampleSlug: sampleDocuments{}},
		Letterheads: sampleDocuments{},
		Labels:      sampleDocuments{},
		Now:         time.Now,
		Meter:       otel.GetMeterProvider().Meter("leadkart/api"),
	})
	srv := httptest.NewServer(servedHandler(otelhttp.NewHandler(mw(newServer(log, wiring.App, wirePlatform(depsOf(pool, time.Now)), wireInventory(depsOf(pool, nil)), wireCrm(depsOf(pool, time.Now)),
		wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, nil)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		withAudit(audit.NewWriter(pool, silentLogger(), time.Now), silentLogger(), otel.GetMeterProvider(), time.Now),
		withDocuments(documents))), "leadkart-api", opts...)))
	t.Cleanup(srv.Close)
	f := e2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, app: wiring.App, persons: wiring.Persons, stamps: wiring.StampCache}
	return printFixture{e2eFixture: f, owner: f.registerAndLogin(t, "print-co"), down: &down, pool: pool, Close: srv.Close}
}

func TestE2E_Documents_RenderTestKind(t *testing.T) {
	t.Parallel()
	f := newPrintFixture(t)
	owner, down := f.owner, f.down

	printOf := func(path string) httpResp {
		return f.authedJSON(t, http.MethodGet, "/api/v1/documents/"+path, owner.AccessToken, nil)
	}
	archived := uuid.NewString()

	first := printOf(string(sampleSlug) + "/" + archived)
	f.wantStatus(t, "first print", first, http.StatusOK)
	assert.Equal(t, "application/pdf", first.header.Get("Content-Type"))
	assert.Equal(t, `inline; filename="S-`+archived+`.pdf"`, first.header.Get("Content-Disposition"))
	assert.Equal(t, "%PDF-1.7 sample", string(first.body))

	unknown := printOf("nope/" + archived)
	f.wantStatus(t, "unknown kind", unknown, http.StatusNotFound)
	assert.Contains(t, string(unknown.body), "document_not_found")

	down.Store(true)
	again := printOf(string(sampleSlug) + "/" + archived)
	f.wantStatus(t, "archived copy", again, http.StatusOK)
	assert.Equal(t, first.body, again.body)

	fresh := printOf(string(sampleSlug) + "/" + uuid.NewString())
	f.wantStatus(t, "renderer down", fresh, http.StatusServiceUnavailable)
	assert.Equal(t, "5", fresh.header.Get("Retry-After"))
	assert.Contains(t, string(fresh.body), "renderer_unavailable")
}

func (sampleDocuments) Letterhead(context.Context, tenant.ID, time.Time) (printdoc.Letterhead, error) {
	return printdoc.Letterhead{}, nil
}
