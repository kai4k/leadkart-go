package ports

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

type itc04Rows struct{ query.JobWorkReader }

func (itc04Rows) Itc04(_ context.Context, _ tenancy.ID, from, to time.Time, _ int) (query.Itc04, error) {
	return query.Itc04{From: from, To: to}, nil
}

type gstCompany struct{}

func (gstCompany) CompanyGST(context.Context, tenancy.ID) (company.GST, error) {
	return company.GST{ID: "c-1", Name: "Acme", StateCode: "29"}, nil
}

// asks records what the export route asked the job for.
type asks struct{ queries []url.Values }

func (a *asks) Request(_ context.Context, _, _ string, _ tablehttp.Format, q url.Values) (string, error) {
	a.queries = append(a.queries, q)
	return "e-1", nil
}

func itc04Ctx(t *testing.T) context.Context {
	t.Helper()
	tid := uuid.NewString()
	return tenancy.WithID(authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid}), tenancy.ID(tid))
}

// The ITC-04 file is asked for on its own route (ADR 0092, ADR 0094): the report route answers JSON
// only, and an ask the job could not build is refused before it is stored.
func TestITC04_TheFileIsAskedForOnlyOnTheExportRoute(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	asked := &asks{}
	s := server{log: log, a: app.Application{Queries: app.Queries{Itc04: query.NewItc04Handler(itc04Rows{}, gstCompany{})}},
		exporter: tablehttp.NewExporter(log, time.Now), requests: asked}
	do := func(h http.HandlerFunc, method, target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequestWithContext(itc04Ctx(t), method, target, nil))
		return rec
	}
	const report, export = "/api/v1/purchase/job-work-returns", "/api/v1/purchase/job-work-returns/export"
	const period = "from=2026-10-01&to=2026-12-31"

	for _, extra := range []string{"&format=csv", "&format=json", "&table=4"} {
		rec := do(s.itc04, http.MethodGet, report+"?"+period+extra)
		require.Equal(t, http.StatusBadRequest, rec.Code, extra)
		require.Contains(t, rec.Body.String(), "invalid_filter", extra)
	}
	require.Equal(t, http.StatusOK, do(s.itc04, http.MethodGet, report+"?"+period).Code)

	for _, bad := range []string{period, period + "&table=5B", "from=2026-10-01&table=4",
		"table=4&from=2025-01-01&to=2026-12-31", "table=4&from=2026-12-31&to=2026-10-01"} {
		require.Equal(t, http.StatusBadRequest, do(s.exportItc04, http.MethodPost, export+"?"+bad).Code, bad)
	}
	require.Empty(t, asked.queries)

	rec := do(s.exportItc04, http.MethodPost, export+"?"+period+"&table=4")
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"id":"e-1"}`, rec.Body.String())
	require.Len(t, asked.queries, 1)
}

func TestItc04Params_KeepsThePeriodAndTheTable(t *testing.T) {
	t.Parallel()
	require.Equal(t, map[string]string{"from": "2026-10-01", "to": "2026-12-31", "table": "5A"},
		itc04Params(url.Values{"from": {"2026-10-01"}, "to": {"2026-12-31"}, "table": {"5A"}}))
	require.Equal(t, map[string]string{"from": "2026-10-01", "table": "5b"},
		itc04Params(url.Values{"from": {"2026-10-01"}, "table": {"5b"}}), "a refused table is kept when it is a code")
	require.Equal(t, map[string]string{"table": "set"}, itc04Params(url.Values{"table": {"Asha Rao"}}))
}
