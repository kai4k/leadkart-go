package ports_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	jwt "github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// rankedVerifier is a member of the credit company at the given hierarchy rank.
type rankedVerifier struct {
	rank  int
	perms []string
}

func (v rankedVerifier) Verify(string) (*jwt.Claims, error) {
	return &jwt.Claims{TenantID: creditTenant.String(), MembershipID: creditMember.String(), SecurityStamp: "s", FamilyID: "f",
		Permissions: v.perms, Rank: &v.rank, RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()}}, nil
}

// gateCall sends one request to the module's routes over an application with only what a.* holds, as a member
// holding perms: a gate that let a request through would reach a nil handler.
func gateCall(t *testing.T, a app.Application, v rankedVerifier, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	a.Now = func() time.Time { return creditNow }
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, a, v, stubStampValidator{}, testExporter(), noAsks{})
	ports.AddBulkRoutes(mux, log, a, openBudget{}, v, stubStampValidator{})
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/purchase"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// PUR-I4, PUR-I13, ADR 0092: what each step needs beyond the permission next to it.
func TestPurchaseHTTP_EachStepNeedsItsOwnPermission(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	admin, rep := int(authority.RankAdmin), int(authority.RankAdmin)+1
	id := uuid.NewString()
	for name, c := range map[string]struct {
		rank             int
		perms            []string
		path, body, code string
	}{
		"a receipt without an order": {admin, []string{pu.Receipts.Manage}, "/goods-receipts", `{}`, "direct_receipt_not_allowed"},
		"releasing a held bill":      {admin, []string{pu.Bills.Read, pu.Bills.Manage}, "/bills/" + id + "/variance-acceptances", "", ""},
		"the payables file":          {admin, []string{pu.Payments.Read}, "/payables/export", "", ""},
		"the ITC-04 file":            {admin, []string{pu.JobWork.Read}, "/job-work-returns/export", "", ""},
		"an import below admin tier": {rep, []string{pu.Suppliers.Import}, "/suppliers/bulk", `{}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			imports := app.Application{Commands: app.Commands{ImportSuppliers: &command.ImportSuppliersHandler{}}}
			rec := gateCall(t, imports, rankedVerifier{rank: c.rank, perms: c.perms}, http.MethodPost, c.path, c.body)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), c.code)
		})
	}
}

type balanceOnly struct{ query.SupplierReader }

func (balanceOnly) Balance(context.Context, tenancy.ID, string) (int64, int64, error) {
	return 500, 700, nil
}

type sectionsSeen struct{ got *query.SummarySections }

func (s sectionsSeen) Summary(_ context.Context, _ tenancy.ID, _, _ time.Time, _ int, sections query.SummarySections) (query.Summary, error) {
	*s.got = sections
	return query.Summary{}, nil
}

// PUR-I5: what is owed is money, read only by who reads bills or payments.
func TestPurchaseHTTP_MoneyIsShownOnlyToWhoReadsIt(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	repo := suppliertest.NewFakeRepository()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(uuid.NewString()), TenantID: creditTenant, Actor: creditMember,
		Details: supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "29"}, Now: creditNow})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), s))
	var sections query.SummarySections
	a := app.Application{Queries: app.Queries{
		GetSupplier: query.NewGetSupplierHandler(repo, balanceOnly{}),
		Summary:     query.NewSummaryHandler(sectionsSeen{got: &sections}),
	}}
	get := func(path string, perms ...string) string {
		rec := gateCall(t, a, rankedVerifier{perms: perms}, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	path := "/suppliers/" + s.ID().String()
	require.NotContains(t, get(path, pu.Suppliers.Read), "outstanding_paise")
	require.NotContains(t, get(path, pu.Suppliers.Read), "on_account_paise")
	require.Contains(t, get(path, pu.Suppliers.Read, pu.Bills.Read), "outstanding_paise")
	require.Contains(t, get(path, pu.Suppliers.Read, pu.Payments.Read), "on_account_paise")

	get("/summary", pu.Orders.Read)
	require.Equal(t, query.SummarySections{Orders: true}, sections)
}

// A release or an edit of a held bill names the version it was read at.
func TestPurchaseHTTP_AHeldBillStepNamesTheVersionRead(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	holder := rankedVerifier{rank: int(authority.RankAdmin), perms: []string{pu.Bills.Manage, pu.Bills.AcceptVariance}}
	id := uuid.NewString()
	for method, path := range map[string]string{http.MethodPost: "/bills/" + id + "/variance-acceptances", http.MethodPut: "/bills/" + id} {
		rec := gateCall(t, app.Application{}, holder, method, path, `{}`)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), `"version"`)
	}
}
