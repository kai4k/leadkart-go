package query

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

type fakeSearcher struct {
	ids    []string
	prefix string
	err    error
}

func (f *fakeSearcher) SupplierIDsByName(_ context.Context, _ tenant.ID, prefix string, limit int) ([]string, error) {
	f.prefix = prefix
	if len(f.ids) > limit {
		return f.ids[:limit], f.err
	}
	return f.ids, f.err
}

// PUR-I24: a list's `q` is a document number of the list's kind, else the start of a supplier name
// resolved to those suppliers' ids (bounded); no q is no search.
func TestResolveSearch(t *testing.T) {
	t.Parallel()
	ctx, tid := t.Context(), tenant.ID("t")

	s := &fakeSearcher{ids: []string{"a", "b"}}
	p, err := resolveSearch(ctx, s, tid, Page{}, docnumber.KindBill)
	require.NoError(t, err)
	require.Equal(t, Search{}, p.Search, "no q, no search")
	require.Empty(t, s.prefix, "and no supplier read")

	p, err = resolveSearch(ctx, s, tid, Page{Q: "PB-0042"}, docnumber.KindBill)
	require.NoError(t, err)
	require.Equal(t, Search{Number: 42}, p.Search)

	p, err = resolveSearch(ctx, s, tid, Page{Q: "Sun Re"}, docnumber.KindBill)
	require.NoError(t, err)
	require.Equal(t, Search{Restricted: true, SupplierIDs: []string{"a", "b"}}, p.Search)
	require.Equal(t, "Sun Re", s.prefix)

	p, err = resolveSearch(ctx, s, tid, Page{Q: "42"}, "")
	require.NoError(t, err)
	require.True(t, p.Search.Restricted, "the supplier list has no number: 42 is a name")

	none := &fakeSearcher{}
	p, err = resolveSearch(ctx, none, tid, Page{Q: "zz"}, docnumber.KindPurchaseOrder)
	require.NoError(t, err)
	require.Equal(t, Search{Restricted: true}, p.Search, "no supplier matches: an empty list, never every document")

	many := make([]string, MaxSearchSuppliers+5)
	_, err = resolveSearch(ctx, &fakeSearcher{ids: many}, tid, Page{Q: "su"}, docnumber.KindPurchaseOrder)
	require.ErrorIs(t, err, ErrSearchTooBroad)

	boom := errors.New("boom")
	_, err = resolveSearch(ctx, &fakeSearcher{err: boom}, tid, Page{Q: "su"}, docnumber.KindPurchaseOrder)
	require.ErrorIs(t, err, boom)
}
