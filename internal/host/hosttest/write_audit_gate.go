package hosttest

import (
	"context"
	"net/http"
	"regexp"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/identity/app"
)

// SyncWriterFake is a strictAuditWriter safe for a server's goroutines.
type SyncWriterFake struct {
	Mu   sync.Mutex
	rows []audit.Entry
	// batches counts the WriteStrictMany calls (each one statement)
	Batches int
}

// WriteStrictMany records a batch's rows, as one statement.
func (f *SyncWriterFake) WriteStrictMany(_ context.Context, es []audit.Entry) error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Batches++
	f.rows = append(f.rows, es...)
	return nil
}

// WriteStrict records the entry.
func (f *SyncWriterFake) WriteStrict(_ context.Context, e audit.Entry) error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.rows = append(f.rows, e)
	return nil
}

// Take returns the recorded entries.
func (f *SyncWriterFake) Take() []audit.Entry {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	out := f.rows
	f.rows = nil
	return out
}

// PathParamRE matches a {param} path segment.
var PathParamRE = regexp.MustCompile(`\{[^}]+\}`)

// FullAuditedServer is the whole tree main serves, built as main builds it (every module, Home,
// Purchase, the import log and the bulk routes), with its route index; its audit rows go to rows.
func FullAuditedServer(t *testing.T, rows *SyncWriterFake) (http.Handler, *host.RouteIndex) {
	t.Helper()
	deps := LazyHostDeps(t)
	importing := host.WireImporting(deps)
	routes := &host.RouteIndex{}
	documents, err := host.WireDocuments(config.DocumentsConfig{}, deps, objectstore.Unconfigured{})
	if err != nil {
		t.Fatalf("wireDocuments: %v", err)
	}
	srv := host.NewServer(SilentLogger(), app.Application{}, host.WirePlatform(deps), importing.Inventory, host.WireCrm(deps), host.WireTasks(deps),
		host.WireDispatch(deps), importing.Orders, host.WireNotifications(deps), host.WireCompanySettings(deps), NoVerifier{}, NoStamp{},
		host.WithAudit(rows, SilentLogger(), noop.NewMeterProvider(), time.Now), host.WithRouteIndex(routes),
		host.WithHome(host.WireHome(deps)), host.WithPurchase(importing.Purchase), host.WithImports(importing.Imports), host.WithBulkImports(AllowEveryChunk{}), host.WithDocuments(documents),
		host.WithEmployeeDocuments(host.WireEmployeeDocuments(deps, documents)),
		host.WithPeople(host.WirePeople(deps)), host.WithAnalytics(host.WireAnalytics(deps)))
	return srv, routes
}
