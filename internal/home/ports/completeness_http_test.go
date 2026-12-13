package ports_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

const completenessCompany = "0190a000-0000-7000-8000-00000000c0de"

// tokens is a verifier that answers the claims registered for a bearer token.
type tokens map[string]*jwt.Claims

func (v tokens) Verify(token string) (*jwt.Claims, error) {
	if c, ok := v[token]; ok {
		return c, nil
	}
	return nil, jwt.ErrInvalidToken
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

func memberOf(perms ...string) *jwt.Claims {
	c := &jwt.Claims{
		TenantID: completenessCompany, TenantSlug: "acme", MembershipID: "0190a000-0000-7000-8000-0000000000aa",
		SecurityStamp: "stamp", FamilyID: "0190a000-0000-7000-8000-0000000000f1", Permissions: perms,
	}
	c.Subject = "0190a000-0000-7000-8000-0000000000ff"
	return c
}

type countsOf struct {
	totals []completeness.Total
	counts []completeness.Count
}

func (c countsOf) Counts(context.Context, tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	return c.totals, c.counts, nil
}

type inboxOf map[string]int64

func (i inboxOf) ToFix(context.Context, tenancy.ID) (map[string]int64, error) { return i, nil }

type companyOf []completeness.Gap

func (g companyOf) CompanyGaps(context.Context, tenancy.ID) ([]completeness.Gap, error) {
	return g, nil
}

// The read is gated by home.data_completeness.view, which tenant.admin implies: an Office Executive
// (no tenant.admin) is refused, an Owner gets the company's counts in the wire shape.
func TestHomeHTTP_DataCompleteness_GateAndShape(t *testing.T) {
	t.Parallel()
	h := query.NewCompletenessHandler(query.CompletenessDeps{
		Counters: []query.CompletenessCounter{countsOf{
			totals: []completeness.Total{{Kind: completeness.KindProduct, Records: 1141, Incomplete: 640}},
			counts: []completeness.Count{
				{Kind: completeness.KindProduct, Field: "dosage_form", Records: 612},
				{Kind: completeness.KindProduct, Field: "hsn_code", Records: 30},
				{Kind: completeness.KindProduct, Field: "pack_size", Records: 0},
			},
		}},
		ToFix:   inboxOf{"products": 12},
		Company: companyOf{completeness.GapOf(completeness.KindCompany, "state")},
	})
	p := permission.IdentityPermissions
	verifier := tokens{
		"owner":     memberOf(p.Meta.TenantAdmin),
		"executive": memberOf(p.Tasks.WorkItems.Read, p.Tasks.WorkItems.Manage),
	}
	mux := http.NewServeMux()
	ports.AddCompletenessRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), &h, verifier, freshStamps{})
	get := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/data-completeness", http.NoBody)
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}

	refused := get("executive")
	require.Equal(t, http.StatusForbidden, refused.Code, refused.Body.String())
	require.Contains(t, refused.Body.String(), `"forbidden"`)

	ok := get("owner")
	require.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
	require.JSONEq(t, `{
		"kinds":[{"kind":"product","total":1141,"incomplete":640}],
		"fields":[
			{"kind":"product","field":"hsn_code","records":30,"blocks":["quoting","invoicing"]},
			{"kind":"product","field":"dosage_form","records":612,"blocks":[]}],
		"to_fix":[{"kind":"products","rows":12}],
		"company":{"missing":[{"field":"state","blocks":["invoicing"]}]}}`, ok.Body.String())
}

// Unwired (no handler), the route is not registered.
func TestHomeHTTP_DataCompleteness_UnwiredIsNotRegistered(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddCompletenessRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, tokens{}, freshStamps{})
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/data-completeness", http.NoBody)
	_, pattern := mux.Handler(r)
	require.Empty(t, pattern)
}

// Every JSON key the answer can carry is a key api/openapi.yaml's DataCompleteness documents, and the
// other way round (the view's parts are the query's read models, as the Home summary's widgets).
func TestDataCompletenessDto_JSONKeys_AreExactlyTheOpenAPISchema(t *testing.T) {
	t.Parallel()
	var full ports.DataCompletenessDto
	fill(reflect.ValueOf(&full).Elem())
	raw, err := json.Marshal(full)
	require.NoError(t, err)
	var answer any
	require.NoError(t, json.Unmarshal(raw, &answer))
	got := keyPaths("", answer, nil)

	spec := loadSpec(t)
	want := schemaPaths(t, spec, "", lookup(t, spec, "components", "schemas", "DataCompleteness"), nil)

	slices.Sort(got)
	slices.Sort(want)
	require.Equal(t, want, got, "the data completeness answer's JSON keys and DataCompleteness in api/openapi.yaml must be the same set")
}
