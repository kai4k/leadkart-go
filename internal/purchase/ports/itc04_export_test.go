package ports

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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
		exporter: tablehttp.NewExporter(slog.New(slog.DiscardHandler), 1, time.Minute, time.Now)}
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
