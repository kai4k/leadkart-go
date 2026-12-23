//go:build integration

package hosttest

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
)

const SampleSlug kind.Slug = "test-sample"

// hiddenSource is the document the test kind's loader keeps from every caller.
const HiddenSource = "0190f1e2-0000-7000-8000-00000000dead"

// sampleDocuments is the loader, the page layout and the labels of the test kind.
type sampleDocuments struct{}

func (sampleDocuments) Load(_ context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	if q.SourceID == HiddenSource {
		return nil, printdoc.ErrSourceNotFound
	}
	return sampleDocument{number: q.SourceID}, nil
}

func (sampleDocuments) Render(string, printdoc.Picturer, string) (printdoc.Page, error) {
	return printdoc.Page{Index: []byte("<html></html>"), Header: []byte("<html></html>"), Footer: []byte("<html></html>")}, nil
}

func (sampleDocuments) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) {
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
	E2eFixture
	Owner RegisteredTenant
	Down  *atomic.Bool
	Pool  *pgxpool.Pool
	// Close stops the server once every request is done.
	Close func()
}

func NewPrintFixture(t *testing.T) printFixture {
	t.Helper()
	return NewPrintFixtureObserved(t, SilentLogger())
}

// newPrintFixtureObserved is newPrintFixture logging to log, its handler traced as opts say.
func NewPrintFixtureObserved(t *testing.T, log *slog.Logger, opts ...otelhttp.Option) printFixture {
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

	pool := StartWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := host.WireIdentity(host.NewHostDeps(pool, NewTestHybridCache(t), nil, time.Now), cfg)
	require.NoError(t, err)
	mw, err := host.BuildPublicChain(cfg, log, idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	require.NoError(t, err)
	deps := DepsOf(pool, time.Now)
	documents := documentsapp.New(documentsapp.Deps{
		Files:      adapters.NewFileRepository(deps.Tx),
		Renditions: adapters.NewRenditionRepository(deps.Tx),
		ShareLinks: adapters.NewShareLinkRepository(deps.Tx),
		Names:      bridges.NewMemberNames(deps.Tx),
		Store:      &MemoryObjects{Objects: map[string][]byte{}},
		Renderer:   adapters.NewGotenberg(renderer.URL, 5*time.Second, adapters.NewRendererClient()),
		Pages:      sampleDocuments{},
		Kinds: kind.Registry{SampleSlug: {
			Slug: SampleSlug, Title: "Sample", ReadPermission: "orders.invoices.read",
			Template: "sample", TemplateVersion: 1,
		}},
		Loaders:     printdoc.Loaders{SampleSlug: sampleDocuments{}},
		Letterheads: sampleDocuments{},
		Labels:      sampleDocuments{},
		Now:         time.Now,
		Meter:       otel.GetMeterProvider().Meter("leadkart/api"),
	})
	srv := httptest.NewServer(host.ServedHandler(otelhttp.NewHandler(mw(host.NewServer(log, wiring.App, host.WirePlatform(DepsOf(pool, time.Now)), host.WireInventory(DepsOf(pool, nil)), host.WireCrm(DepsOf(pool, time.Now)),
		host.WireTasks(DepsOf(pool, nil)), host.WireDispatch(DepsOf(pool, nil)), host.WireOrders(DepsOf(pool, nil)), host.WireNotifications(DepsOf(pool, nil)), host.WireCompanySettings(DepsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		host.WithAudit(audit.NewWriter(pool, SilentLogger(), time.Now), SilentLogger(), otel.GetMeterProvider(), time.Now),
		host.WithDocuments(documents))), "leadkart-api", opts...)))
	t.Cleanup(srv.Close)
	f := E2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, App: wiring.App, Persons: wiring.Persons, Stamps: wiring.StampCache}
	return printFixture{E2eFixture: f, Owner: f.RegisterAndLogin(t, "print-co"), Down: &down, Pool: pool, Close: srv.Close}
}

func (sampleDocuments) Letterhead(context.Context, tenancy.ID, time.Time) (printdoc.Letterhead, error) {
	return printdoc.Letterhead{}, nil
}
