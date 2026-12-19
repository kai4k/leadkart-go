package tablehttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const exportTarget = "/api/v1/crm/leads/export?format=csv"

var exportList = &listquery.ListSpec{Key: "crm.leads", Filters: []string{"q", "status", "assignee"}}

func exportSpec() tablehttp.Export[row] {
	text := column("name", tablehttp.KindText, false)
	text.Label = "Name"
	text.Value = func(r row) tablehttp.Cell { return tablehttp.Text(r.name) }
	money := column("amount_paise", tablehttp.KindMoney, true)
	money.Label = "Amount"
	day := column("day", tablehttp.KindDate, false)
	day.Label = "Day"
	day.Value = func(row) tablehttp.Cell { return tablehttp.Date(time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)) }
	return tablehttp.Export[row]{
		Stem: "leads", Sheet: "Leads", List: exportList, TextParams: []string{"q"},
		Columns: []tablehttp.Column[row]{text, money, day},
	}
}

type who struct {
	tenant tenancy.ID
	member string
}

type whoKey struct{}

func as(ctx context.Context, tenant tenancy.ID, member string) context.Context {
	return context.WithValue(ctx, whoKey{}, who{tenant, member})
}

// caller reads who [as] named, else one default member.
func caller(ctx context.Context) (tenancy.ID, string, bool) {
	if w, ok := ctx.Value(whoKey{}).(who); ok {
		return w.tenant, w.member, w.member != ""
	}
	return "t1", "m1", true
}

func exporterWith(limits tablehttp.Limits) *tablehttp.Exporter {
	return tablehttp.NewExporter(slog.New(slog.DiscardHandler), limits, caller,
		func() time.Time { return time.Date(2026, 11, 30, 19, 0, 0, 0, time.UTC) })
}

// exporter has slots exports at once, all of them open to one member.
func exporter(slots int) *tablehttp.Exporter {
	return exporterWith(tablehttp.Limits{Slots: slots, TenantSlots: slots, MemberSlots: slots, Deadline: time.Minute, Stall: time.Minute})
}

func count(n int) tablehttp.Probe {
	return func(context.Context, int) (int, error) { return n, nil }
}

func walkOf(rows ...row) tablehttp.Walk[row] {
	return func(_ context.Context, yield func(row) bool) error {
		for _, r := range rows {
			if !yield(r) {
				break
			}
		}
		return nil
	}
}

type notes []tablehttp.Outcome

func (n *notes) note(_ context.Context, o tablehttp.Outcome) { *n = append(*n, o) }

func discardNote(context.Context, tablehttp.Outcome) {}

func run(t *testing.T, target string, spec tablehttp.Export[row], probe tablehttp.Probe, walk tablehttp.Walk[row]) (*httptest.ResponseRecorder, notes) {
	t.Helper()
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	tablehttp.Run(exporter(1), rec, req, spec, probe, walk, 330, n.note)
	return rec, n
}

func problem(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p))
	return p
}

func TestRun_CSVHasBOMHeaderAndFormattedCells(t *testing.T) {
	t.Parallel()
	rec, _ := run(t, exportTarget, exportSpec(), count(1), walkOf(row{name: "Asha", paise: 123450}))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "\uFEFFName,Amount,Day\r\nAsha,1234.50,2026-11-03\r\n", rec.Body.String())
	assert.Equal(t, "text/csv; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="leads-2026-12-01.csv"`, rec.Header().Get("Content-Disposition"), "the IST business day")
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Empty(t, rec.Header().Get("Content-Length"))
}

func TestRun_NeutralisesFormulaCells(t *testing.T) {
	t.Parallel()
	rec, _ := run(t, exportTarget, exportSpec(), count(1), walkOf(row{name: `=HYPERLINK("x")`, paise: -5}))

	assert.Contains(t, rec.Body.String(), `"'=HYPERLINK(""x"")",-0.05`, "a negative amount stays a number")
}

func TestRun_OverTheCapRefusesBeforeAnyByte(t *testing.T) {
	t.Parallel()
	var asked int
	probe := func(_ context.Context, limit int) (int, error) { asked = limit; return limit, nil }
	walked := false
	rec, n := run(t, exportTarget, exportSpec(), probe, func(context.Context, func(row) bool) error {
		walked = true
		return nil
	})

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Equal(t, tablehttp.MaxExportRows+1, asked)
	assert.False(t, walked)
	assert.Empty(t, rec.Header().Get("Content-Disposition"))
	p := problem(t, rec.Body.Bytes())
	assert.Equal(t, "export_too_large", p["error"])
	assert.InDelta(t, tablehttp.MaxExportRows, p["max_rows"], 0)
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)
	assert.Zero(t, n[0].Rows)
}

func TestRun_AFailedProbeIsAnInternalError(t *testing.T) {
	t.Parallel()
	rec, n := run(t, exportTarget, exportSpec(), func(context.Context, int) (int, error) {
		return 0, errors.New("db down")
	}, walkOf())

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "db down")
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)
}

func TestRun_InvalidFormat(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"", "pdf", "json"} {
		rec, n := run(t, "/api/v1/crm/leads/export?format="+format, exportSpec(), count(0), walkOf())

		require.Equal(t, http.StatusBadRequest, rec.Code, format)
		assert.Equal(t, "invalid_format", problem(t, rec.Body.Bytes())["error"], format)
		require.Len(t, n, 1, format)
		assert.True(t, n[0].Refused, format)
	}
}

func TestRun_NotesFormatRowsAndParams(t *testing.T) {
	t.Parallel()
	_, n := run(t, exportTarget+"&q=Asha+Rao&status=new&foo=1", exportSpec(), count(2), walkOf(row{}, row{}))

	require.Len(t, n, 1)
	assert.Equal(t, tablehttp.Outcome{
		Format: tablehttp.FormatCSV, Rows: 2, Params: map[string]string{"q": "set", "status": "new"},
	}, n[0])
}

func TestAuditParams_NeverKeepsFreeText(t *testing.T) {
	t.Parallel()
	list := &listquery.ListSpec{Filters: []string{"q", "phone", "id", "from", "status", "city", "long", "team", "two"}}
	q := url.Values{
		"q": {"ravi"}, "phone": {"9812345678"}, "id": {"0198c2a1-7b1e-7cc3-9d0a-2f6e5b4a1c90"},
		"from": {"2026-04-01"}, "status": {"new"}, "city": {"New Delhi"}, "long": {strings.Repeat("a", 33)},
		"team": {""}, "two": {"a", "b"}, "sort": {"created_at:desc"}, "cursor": {"abc"},
	}

	assert.Equal(t, map[string]string{
		"q": "set", "phone": "set", "id": "0198c2a1-7b1e-7cc3-9d0a-2f6e5b4a1c90", "from": "2026-04-01",
		"status": "new", "city": "set", "long": "set", "two": "set", "sort": "created_at:desc",
	}, tablehttp.AuditParams(q, list, nil), "q and phone are free text whether the caller names them or not")
	assert.Equal(t, map[string]string{"status": "set"},
		tablehttp.AuditParams(url.Values{"status": {"new"}}, list, []string{"status"}))
}

// answer is what a client saw of a served export; the body is closed with the test.
type answer struct {
	StatusCode int
	Body       io.Reader
}

// streamed serves one export over a real connection, so deadlines and flushes are real.
func streamed(t *testing.T, ex *tablehttp.Exporter, writeTimeout time.Duration, walk tablehttp.Walk[row], note tablehttp.Note) answer {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tablehttp.Run(ex, w, r, exportSpec(), count(1), walk, 330, note)
	}))
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+exportTarget, nil)
	require.NoError(t, err)
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })
	return answer{StatusCode: res.StatusCode, Body: res.Body}
}

func TestRun_HeadersLeaveBeforeTheWalk(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	res := streamed(t, exporter(1), time.Minute, func(context.Context, func(row) bool) error {
		<-release
		return nil
	}, discardNote)

	assert.Equal(t, http.StatusOK, res.StatusCode, "answered while the walk is still blocked")
	close(release)
	_, err := io.ReadAll(res.Body)
	require.NoError(t, err)
}

type flushCounter struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushCounter) Flush() { f.flushes++ }

func TestRun_FlushesEveryPage(t *testing.T) {
	t.Parallel()
	rec := &flushCounter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, exportTarget, nil)
	tablehttp.Run(exporter(1), rec, req, exportSpec(), count(450), walkOf(make([]row, 450)...), 330, discardNote)

	assert.Equal(t, 4, rec.flushes, "the headers, two full pages of 200 and the rest")
}

func TestRun_AFailureAfterTheHeadersAbortsTheConnection(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func() error{
		"error": func() error { return errors.New("page two failed") },
		"panic": func() error { panic("boom") },
	} {
		noted := make(chan tablehttp.Outcome, 2)
		res := streamed(t, exporter(1), time.Minute, func(_ context.Context, yield func(row) bool) error {
			yield(row{name: "Asha"})
			return fail()
		}, func(_ context.Context, o tablehttp.Outcome) { noted <- o })

		_, err := io.ReadAll(res.Body)
		require.Error(t, err, name+": a cut file never ends cleanly")
		o := <-noted
		assert.True(t, o.Aborted, name)
		assert.False(t, o.Refused, name)
		assert.Empty(t, noted, name+": noted once")
	}
}

func TestRun_BusyWhenEverySlotIsTaken(t *testing.T) {
	t.Parallel()
	ex := exporter(2)
	release := make(chan struct{})
	blocked := func(context.Context, func(row) bool) error { <-release; return nil }
	first := streamed(t, ex, time.Minute, blocked, discardNote)
	second := streamed(t, ex, time.Minute, blocked, discardNote)

	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, exportTarget, nil)
	tablehttp.Run(ex, rec, req, exportSpec(), count(0), walkOf(), 330, n.note)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))
	assert.Equal(t, "export_busy", problem(t, rec.Body.Bytes())["error"])
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)

	close(release)
	for _, res := range []answer{first, second} {
		_, err := io.ReadAll(res.Body)
		require.NoError(t, err)
	}
}

func TestRun_ExtendsTheWriteDeadline(t *testing.T) {
	t.Parallel()
	// the fixed business clock is in the past: the socket deadline must not come from it
	ex := exporter(1)
	res := streamed(t, ex, 200*time.Millisecond, func(ctx context.Context, yield func(row) bool) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		yield(row{name: "late"})
		return nil
	}, discardNote)

	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "late")
}

// Rows added between the probe and the walk must not be dropped from a file that ends cleanly.
func TestRun_AListThatGrewPastTheCapAbortsTheFile(t *testing.T) {
	t.Parallel()
	for format, rowCap := range map[string]int{"csv": tablehttp.MaxExportRows, "xlsx": tablehttp.MaxXLSXRows} {
		var n notes
		grown := func(_ context.Context, yield func(row) bool) error {
			for range rowCap + 1 {
				if !yield(row{}) {
					break
				}
			}
			return nil
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x/export?format="+format, nil)
		assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
			tablehttp.Run(exporter(1), httptest.NewRecorder(), req, exportSpec(), count(rowCap), grown, 330, n.note)
		}, format)
		require.Len(t, n, 1, format)
		assert.True(t, n[0].Aborted, format)
		assert.Equal(t, rowCap, n[0].Rows, format)
	}
}
