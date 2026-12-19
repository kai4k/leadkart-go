package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

type itc04Rows struct{ query.JobWorkReader }

func (itc04Rows) Itc04(_ context.Context, _ tenant.ID, from, to time.Time, _ int) (query.Itc04, error) {
	return query.Itc04{From: from, To: to}, nil
}

type gstCompany struct{}

func (gstCompany) CompanyGST(context.Context, tenant.ID) (company.GST, error) {
	return company.GST{ID: "c-1", Name: "Acme", StateCode: "29"}, nil
}

// The ITC-04 file has its own route (ADR 0092): the report route answers JSON only.
func TestITC04_CSVIsServedOnlyOnTheExportRoute(t *testing.T) {
	t.Parallel()
	s := server{log: slog.New(slog.DiscardHandler),
		a:        app.Application{Queries: app.Queries{Itc04: query.NewItc04Handler(itc04Rows{}, gstCompany{})}},
		exporter: tablehttp.NewExporter(slog.New(slog.DiscardHandler), tablehttp.DefaultLimits(), authn.ExportCaller, time.Now)}
	get := func(h http.HandlerFunc, target string) *httptest.ResponseRecorder {
		tid := uuid.NewString()
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid}), tenancy.ID(tid))
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil))
		return rec
	}
	const report, export = "/api/v1/purchase/job-work-returns", "/api/v1/purchase/job-work-returns/export"
	const period = "from=2026-10-01&to=2026-12-31"

	for _, extra := range []string{"&format=csv", "&format=json", "&table=4"} {
		rec := get(s.itc04, report+"?"+period+extra)
		require.Equal(t, http.StatusBadRequest, rec.Code, extra)
		require.Contains(t, rec.Body.String(), "invalid_filter", extra)
	}
	require.Equal(t, http.StatusOK, get(s.itc04, report+"?"+period).Code)

	rec := get(s.exportItc04, export+"?"+period+"&table=4")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "text/csv; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Header().Get("Content-Disposition"), "itc-04-table-4-2026-10-01-to-2026-12-31.csv")
	require.True(t, strings.HasPrefix(rec.Body.String(), itc04Table4Header[0]+","), rec.Body.String())

	for _, bad := range []string{period, period + "&table=5B", "from=2026-10-01&table=4"} {
		require.GreaterOrEqual(t, get(s.exportItc04, export+"?"+bad).Code, http.StatusBadRequest, bad)
	}
}

// held is an Itc04 reader that waits until release closes and counts how often it was read.
type held struct {
	query.JobWorkReader
	reads            *atomic.Int32
	entered, release chan struct{}
}

func (h held) Itc04(ctx context.Context, _ tenant.ID, from, to time.Time, _ int) (query.Itc04, error) {
	h.reads.Add(1)
	if _, ok := ctx.Deadline(); !ok {
		return query.Itc04{}, errors.New("read outside the export deadline")
	}
	h.entered <- struct{}{}
	<-h.release
	return query.Itc04{From: from, To: to}, nil
}

func TestITC04_ExportReadsOnlyInsideAnExportSlot(t *testing.T) {
	t.Parallel()
	h := held{reads: &atomic.Int32{}, entered: make(chan struct{}, 2), release: make(chan struct{})}
	log := slog.New(slog.DiscardHandler)
	s := server{log: log, a: app.Application{Queries: app.Queries{Itc04: query.NewItc04Handler(h, gstCompany{})}},
		exporter: tablehttp.NewExporter(log, tablehttp.DefaultLimits(), authn.ExportCaller, time.Now)}
	tid := uuid.NewString()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid}), tenancy.ID(tid))
	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.exportItc04(rec, httptest.NewRequestWithContext(ctx, http.MethodGet,
			"/api/v1/purchase/job-work-returns/export?from=2026-10-01&to=2026-12-31&table=4", nil))
		return rec
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- get() }()
	<-h.entered

	busy := get()
	close(h.release)

	require.Equal(t, http.StatusTooManyRequests, busy.Code, busy.Body.String())
	require.Equal(t, http.StatusOK, (<-first).Code)
	require.Equal(t, int32(1), h.reads.Load(), "a refused export reads nothing")
}

func TestItc04Params_KeepsThePeriodAndTheTable(t *testing.T) {
	t.Parallel()
	require.Equal(t, map[string]string{"from": "2026-10-01", "to": "2026-12-31", "table": "5A"},
		itc04Params(url.Values{"from": {"2026-10-01"}, "to": {"2026-12-31"}, "table": {"5A"}}))
	require.Equal(t, map[string]string{"from": "2026-10-01", "table": "5b"},
		itc04Params(url.Values{"from": {"2026-10-01"}, "table": {"5b"}}), "a refused table is kept when it is a code")
	require.Equal(t, map[string]string{"table": "set"}, itc04Params(url.Values{"table": {"Asha Rao"}}))
}

// A period the return refuses is refused before a slot is asked for, as the report route refuses it.
func TestITC04_ExportRefusesABadPeriodWithoutASlot(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	busy := tablehttp.DefaultLimits()
	h := held{reads: &atomic.Int32{}, entered: make(chan struct{}, 2), release: make(chan struct{})}
	s := server{log: log, a: app.Application{Queries: app.Queries{Itc04: query.NewItc04Handler(h, gstCompany{})}},
		exporter: tablehttp.NewExporter(log, busy, authn.ExportCaller, time.Now)}
	tid := uuid.NewString()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid}), tenancy.ID(tid))
	get := func(period string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.exportItc04(rec, httptest.NewRequestWithContext(ctx, http.MethodGet,
			"/api/v1/purchase/job-work-returns/export?table=4&"+period, nil))
		return rec
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- get("from=2026-10-01&to=2026-12-31") }()
	<-h.entered

	long, backwards := get("from=2025-01-01&to=2026-12-31"), get("from=2026-12-31&to=2026-10-01")
	close(h.release)
	<-first

	for _, rec := range []*httptest.ResponseRecorder{long, backwards} {
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "invalid_filter")
	}
}
