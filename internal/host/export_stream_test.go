package host_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// The served chain (telemetry, the public chain with its request log and recover, authentication and
// the write audit) wraps the response writer several times over. An export still flushes its headers
// before the walk ends and moves its own write deadline past the server's.
func TestExport_StreamsThroughTheServedChain(t *testing.T) {
	t.Parallel()
	const writeTimeout = 200 * time.Millisecond
	v := hosttest.ChainVerifier{"tok": hosttest.ChainClaims("0198c000-0000-7000-8000-000000000001", "0198c000-0000-7000-8000-000000000002")}
	mw, err := host.BuildPublicChain(hosttest.ChainConfig("none"), hosttest.SilentLogger(), idempotency.NewInMemoryStore(time.Now), v, time.Now, nil)
	require.NoError(t, err)

	ex := tablehttp.NewExporter(hosttest.SilentLogger(), tablehttp.DefaultLimits(), authn.ExportCaller, time.Now)
	headersSeen := make(chan struct{})
	columns := []tablehttp.Column[string]{{
		ColumnMeta: tablehttp.ColumnMeta{Key: "name", Label: "Name", Kind: tablehttp.KindText},
		Value:      tablehttp.Text,
	}}
	walk := func(ctx context.Context, yield func(string) bool) error {
		select {
		case <-headersSeen:
		case <-ctx.Done():
			return ctx.Err()
		}
		// outlast the server's write deadline before the first row
		select {
		case <-time.After(2 * writeTimeout):
		case <-ctx.Done():
			return ctx.Err()
		}
		yield("late")
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/things/export", authn.RequireAuth(v)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tablehttp.Run(ex, w, r, tablehttp.Export[string]{Stem: "things", Sheet: "Things", Columns: columns},
			func(context.Context, int) (int, error) { return 1, nil }, walk, 330, func(context.Context, tablehttp.Outcome) {})
	})))
	audited := authn.AuditWrites(func(context.Context, authn.WriteRecord) {}, time.Now)(mux)
	srv := httptest.NewUnstartedServer(otelhttp.NewHandler(mw(audited), "test"))
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/things/export?format=csv", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer tok")
	// Do returns once the headers have arrived, which is before the walk has produced anything.
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	close(headersSeen)
	require.Equal(t, http.StatusOK, res.StatusCode)

	lines := bufio.NewScanner(res.Body)
	var got []string
	for lines.Scan() {
		got = append(got, lines.Text())
	}
	require.NoError(t, lines.Err())
	require.Len(t, got, 2)
	assert.Equal(t, "late", got[1])
}
