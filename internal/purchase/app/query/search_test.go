package query

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

type fakeSearcher struct {
	ids    []string
	prefix string
	err    error
}

func (f *fakeSearcher) SupplierIDsByName(_ context.Context, _ tenancy.ID, prefix string, limit int) ([]string, error) {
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
	ctx, tid := t.Context(), tenancy.ID("t")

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

type fakeRefs struct {
	fakeSearcher
	docs   []string
	key    string
	number int64
}

func (f *fakeRefs) DocumentIDsByRef(_ context.Context, _ tenancy.ID, key string, number int64, limit int) ([]string, error) {
	f.key, f.number = key, number
	if len(f.docs) > limit {
		return f.docs[:limit], nil
	}
	return f.docs, nil
}

// The bill and receipt lists' `q` is also the start of the supplier's own number; what matches none is
// searched as before (document number, else supplier name).
func TestResolveRefSearch(t *testing.T) {
	t.Parallel()
	ctx, tid := t.Context(), tenancy.ID("t")
	run := func(f *fakeRefs, q string) (Search, error) {
		p, err := resolveRefSearch(ctx, f, tid, Page{Q: q}, docnumber.KindBill)
		return p.Search, err
	}

	f := &fakeRefs{docs: []string{"d"}}
	s, err := run(f, "inv/00-4")
	require.NoError(t, err)
	require.Equal(t, Search{DocumentIDs: []string{"d"}}, s)
	require.Equal(t, "INV004", f.key, "compared as the duplicate guard compares it")
	require.Zero(t, f.number)

	_, err = run(f, "42")
	require.NoError(t, err)
	require.Equal(t, int64(42), f.number, "digits are a document number too")

	for q, want := range map[string]Search{
		"PB-0042": {Number: 42},
		"Sun Re":  {Restricted: true},
		"--":      {Restricted: true},
	} {
		f = &fakeRefs{docs: []string{"d"}}
		s, err = run(f, q)
		require.NoError(t, err)
		require.Equal(t, want, s, q)
		require.Empty(t, f.key, q)
	}

	s, err = run(&fakeRefs{}, "42")
	require.NoError(t, err)
	require.Equal(t, Search{Number: 42}, s, "no such invoice: the number alone")

	many := make([]string, MaxSearchDocuments+5)
	_, err = run(&fakeRefs{docs: many}, "inv1")
	require.ErrorIs(t, err, ErrSearchTooBroad)
	s, err = run(&fakeRefs{docs: many}, "42")
	require.NoError(t, err)
	require.Equal(t, Search{Number: 42}, s, "a number stays searchable however many invoices start with it")
}
