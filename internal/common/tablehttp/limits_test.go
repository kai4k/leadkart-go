// arch-test:no-synctest — real sockets and their deadlines are the thing under test.
package tablehttp_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// asking runs one export of a member on ex, held open until release closes.
func asking(t *testing.T, ex *tablehttp.Exporter, tenant tenancy.ID, member string, release <-chan struct{}) (status func() int, done <-chan struct{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	entered, end := make(chan struct{}), make(chan struct{})
	req := httptest.NewRequestWithContext(as(t.Context(), tenant, member), http.MethodGet, exportTarget, nil)
	go func() {
		defer close(end)
		tablehttp.Run(ex, rec, req, exportSpec(), count(0), func(context.Context, func(row) bool) error {
			close(entered)
			<-release
			return nil
		}, 330, discardNote)
	}()
	select {
	case <-entered:
		return func() int { return http.StatusOK }, end
	case <-end:
		return func() int { return rec.Code }, end
	}
}

func TestExporter_CapsAMemberACompanyAndTheProcess(t *testing.T) {
	t.Parallel()
	ex := exporterWith(tablehttp.DefaultLimits())
	release := make(chan struct{})
	var running []<-chan struct{}
	ask := func(tenant tenancy.ID, member string) int {
		status, done := asking(t, ex, tenant, member, release)
		running = append(running, done)
		return status()
	}

	assert.Equal(t, http.StatusOK, ask("a", "1"))
	assert.Equal(t, http.StatusTooManyRequests, ask("a", "1"), "one export a member")
	assert.Equal(t, http.StatusOK, ask("a", "2"))
	assert.Equal(t, http.StatusTooManyRequests, ask("a", "3"), "two a company")
	assert.Equal(t, http.StatusOK, ask("b", "1"))
	assert.Equal(t, http.StatusOK, ask("c", "1"))
	assert.Equal(t, http.StatusTooManyRequests, ask("d", "1"), "four a process")

	close(release)
	for _, done := range running {
		<-done
	}
	assert.Equal(t, http.StatusOK, ask("a", "1"), "finished exports give their places back")
	<-running[len(running)-1]
}

func TestExporter_RefusesARequestWithoutACaller(t *testing.T) {
	t.Parallel()
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(as(t.Context(), "a", ""), http.MethodGet, exportTarget, nil)
	tablehttp.Run(exporter(1), rec, req, exportSpec(), count(0), walkOf(), 330, n.note)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)
}

func stallingIn(stall time.Duration) *tablehttp.Exporter {
	return exporterWith(tablehttp.Limits{Slots: 1, TenantSlots: 1, MemberSlots: 1, Deadline: time.Minute, Stall: stall})
}

func TestExporter_AClientThatStopsReadingFreesItsSlot(t *testing.T) {
	t.Parallel()
	wide := strings.Repeat("x", 4096)
	noted := make(chan tablehttp.Outcome, 1)
	// the body is never read: the socket buffers fill and the writes block
	streamed(t, stallingIn(200*time.Millisecond), time.Minute, func(_ context.Context, yield func(row) bool) error {
		for range tablehttp.MaxExportRows {
			if !yield(row{name: wide}) {
				break
			}
		}
		return nil
	}, func(_ context.Context, o tablehttp.Outcome) { noted <- o })

	select {
	case o := <-noted:
		assert.True(t, o.Aborted)
		assert.Less(t, o.Rows, tablehttp.MaxExportRows)
	case <-time.After(20 * time.Second):
		t.Fatal("the stalled client still holds its slot")
	}
}

// The stall time bounds a write to the client, not a slow page of the walk.
func TestExporter_ASlowWalkIsNotAStalledClient(t *testing.T) {
	t.Parallel()
	res := streamed(t, stallingIn(100*time.Millisecond), time.Minute, func(_ context.Context, yield func(row) bool) error {
		for range tablehttp.ExportPageSize + 1 {
			yield(row{name: "early"})
		}
		time.Sleep(400 * time.Millisecond) // arch-test:wait-justified — a real walk gap longer than the real socket stall time
		yield(row{name: "late"})
		return nil
	}, discardNote)

	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "late")
}

// The server's write timeout is set when the request is read: a refusal that comes after a long
// prepare must still reach the client.
func TestExporter_ARefusalAfterASlowPrepareReachesTheClient(t *testing.T) {
	t.Parallel()
	ex := exporter(1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tablehttp.Run(ex, w, r, exportSpec(), func(context.Context, int) (int, error) {
			time.Sleep(400 * time.Millisecond) // arch-test:wait-justified — a real prepare longer than the real server write timeout
			return tablehttp.MaxExportRows + 1, nil
		}, walkOf(), 330, discardNote)
	}))
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+exportTarget, nil)
	require.NoError(t, err)

	res, err := srv.Client().Do(req)

	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })
	assert.Equal(t, http.StatusUnprocessableEntity, res.StatusCode)
}

// closedConn answers as a response whose connection is already closed.
type closedConn struct{ *httptest.ResponseRecorder }

func (closedConn) SetWriteDeadline(time.Time) error {
	return &net.OpError{Op: "set", Net: "tcp", Err: net.ErrClosed}
}

func (closedConn) Write([]byte) (int, error) { return 0, net.ErrClosed }

func TestExporter_AGoneClientLogsNoDeadlineError(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	ex := tablehttp.NewExporter(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
		tablehttp.DefaultLimits(), caller, time.Now)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, exportTarget, nil)

	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		tablehttp.Run(ex, closedConn{httptest.NewRecorder()}, req, exportSpec(), count(0), walkOf(), 330, discardNote)
	})

	assert.Contains(t, logs.String(), "export: aborted")
	assert.NotContains(t, logs.String(), "write deadline")
}
