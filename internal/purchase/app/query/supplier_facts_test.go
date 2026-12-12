package query_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// factsReader answers from a fixed supplier list, names compared as the list compares them.
type factsReader struct {
	list      []query.SupplierFact
	keyOf     map[string]string // supplier id -> the source key it landed under
	asked     [][]string
	askedKeys [][]string
}

func (r *factsReader) SupplierFactsByIDs(_ context.Context, _ tenant.ID, ids []string) ([]query.SupplierFact, error) {
	var out []query.SupplierFact
	for _, f := range r.list {
		if slices.Contains(ids, f.ID) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (r *factsReader) SupplierFactsByKeys(_ context.Context, _ tenant.ID, keys []string) (map[string]query.SupplierFact, error) {
	r.askedKeys = append(r.askedKeys, keys)
	out := map[string]query.SupplierFact{}
	for _, f := range r.list {
		if k, ok := r.keyOf[f.ID]; ok && slices.Contains(keys, k) {
			out[k] = f
		}
	}
	return out, nil
}

func (r *factsReader) SupplierFactsByNames(_ context.Context, _ tenant.ID, names []string) (map[string][]query.SupplierFact, error) {
	r.asked = append(r.asked, names)
	out := map[string][]query.SupplierFact{}
	for _, n := range names {
		for _, f := range r.list {
			if strings.EqualFold(strings.TrimSpace(n), f.Name) {
				out[n] = append(out[n], f)
			}
		}
	}
	return out, nil
}

func TestSupplierFacts_ANameResolvesOnlyToOneSupplier(t *testing.T) {
	t.Parallel()
	r := &factsReader{list: []query.SupplierFact{
		{ID: "a", Name: "Medisun Labs", MfgLicence: "ML-1"},
		{ID: "b", Name: "Twin Pharma"},
		{ID: "c", Name: "Twin Pharma"},
	}}
	got, err := query.NewSupplierFactsHandler(r).Handle(t.Context(), query.SupplierFactsQuery{
		TenantID: tenant.ID("t"), IDs: []string{"b", "zz"}, Names: []string{"medisun labs", "Twin Pharma", "medisun labs", "Nobody"},
	})
	require.NoError(t, err)
	require.Equal(t, map[string]query.SupplierFact{"b": {ID: "b", Name: "Twin Pharma"}}, got.ByID)
	require.Equal(t, map[string]query.SupplierFact{"medisun labs": {ID: "a", Name: "Medisun Labs", MfgLicence: "ML-1"}}, got.ByName,
		"a name two suppliers share is no match")
	require.Equal(t, [][]string{{"Nobody", "Twin Pharma", "medisun labs"}}, r.asked, "each name is asked once")
}

func TestSupplierFacts_NothingAskedReadsNothing(t *testing.T) {
	t.Parallel()
	r := &factsReader{}
	got, err := query.NewSupplierFactsHandler(r).Handle(t.Context(), query.SupplierFactsQuery{TenantID: tenant.ID("t")})
	require.NoError(t, err)
	require.Empty(t, got.ByID)
	require.Empty(t, got.ByName)
	require.Empty(t, r.asked)
}

// A supplier an import landed is read by the key it landed under: the facts come back by key, a key no
// supplier carries is absent, and each key is asked once.
func TestSupplierFacts_ByKey(t *testing.T) {
	t.Parallel()
	r := &factsReader{
		list:  []query.SupplierFact{{ID: "a", Name: "Medisun Labs", MfgLicence: "ML-1"}, {ID: "b", Name: "Aster Pharma"}},
		keyOf: map[string]string{"a": "SUP-1", "b": "SUP-2"},
	}
	got, err := query.NewSupplierFactsHandler(r).Handle(t.Context(), query.SupplierFactsQuery{
		TenantID: tenant.ID("t"), Keys: []string{"SUP-1", "NOPE", "SUP-1"},
	})
	require.NoError(t, err)
	require.Equal(t, map[string]query.SupplierFact{"SUP-1": {ID: "a", Name: "Medisun Labs", MfgLicence: "ML-1"}}, got.ByKey)
	require.Equal(t, [][]string{{"NOPE", "SUP-1"}}, r.askedKeys, "each key is asked once, in order")
	require.Empty(t, r.asked, "no names asked: none read")
}
