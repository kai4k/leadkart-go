package query_test

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// fakeSearchIndex is an inline minimal [query.SearchIndex].
// Supports: both-categories enabled, DeadlineExceeded → HasPartial, non-deadline error → bubbles.
type fakeSearchIndex struct {
	personsRows  []query.SearchPersonHit
	personsErr   error
	tenantsRows  []query.SearchTenantHit
	tenantsErr   error
	personsCalls atomic.Int32
	tenantsCalls atomic.Int32
	// personsCapturedQ / tenantsCapturedQ record the first q forwarded
	// by the handler (after trim + clamp). Concurrent fanout → first only.
	personsCapturedQ string
	tenantsCapturedQ string
	personsLimit     int32
	// personsBlock simulates a slow query; held until released or ctx cancels.
	personsBlock chan struct{}
}

func (f *fakeSearchIndex) SearchPersons(ctx context.Context, q string, limit int32) ([]query.SearchPersonHit, error) {
	f.personsCalls.Add(1)
	f.personsLimit = limit
	if f.personsCapturedQ == "" {
		f.personsCapturedQ = q
	}
	if f.personsBlock != nil {
		select {
		case <-f.personsBlock:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.personsErr != nil {
		return nil, f.personsErr
	}
	return f.personsRows, nil
}

func (f *fakeSearchIndex) SearchTenants(_ context.Context, q string, _ int32) ([]query.SearchTenantHit, error) {
	f.tenantsCalls.Add(1)
	if f.tenantsCapturedQ == "" {
		f.tenantsCapturedQ = q
	}
	if f.tenantsErr != nil {
		return nil, f.tenantsErr
	}
	return f.tenantsRows, nil
}

var _ query.SearchIndex = (*fakeSearchIndex)(nil)

// ----- SearchHandler -------------------------------------------------------

func TestSearch_RejectsShortQuery(t *testing.T) {
	t.Parallel()
	h := query.NewSearchHandler(&fakeSearchIndex{})
	cases := []struct {
		name string
		q    string
	}{
		{"empty", ""},
		{"one char", "a"},
		{"whitespace-only", "   "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := h.Handle(t.Context(), query.SearchQuery{Q: c.q, IncludePersons: true})
			if !errors.Is(err, query.ErrSearchQueryTooShort) {
				t.Fatalf("err = %v, want ErrSearchQueryTooShort", err)
			}
		})
	}
}

func TestSearch_NoCategoriesEnabled_ReturnsEmptyView(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{}
	h := query.NewSearchHandler(idx)
	view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(view.Persons) != 0 || len(view.Tenants) != 0 {
		t.Errorf("non-empty view: %+v", view)
	}
	if view.HasPartial {
		t.Errorf("HasPartial = true")
	}
	if idx.personsCalls.Load() != 0 || idx.tenantsCalls.Load() != 0 {
		t.Errorf("index called despite no categories")
	}
}

func TestSearch_PersonsOnly(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{
		personsRows: []query.SearchPersonHit{{ID: "p1", Email: faketest.New(t).Email("a"), FirstName: "A", LastName: "B"}},
	}
	h := query.NewSearchHandler(idx)
	view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(view.Persons) != 1 || len(view.Tenants) != 0 {
		t.Errorf("rows wrong: %+v", view)
	}
	if idx.tenantsCalls.Load() != 0 {
		t.Errorf("tenants called when not requested")
	}
}

func TestSearch_TenantsOnly(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{
		tenantsRows: []query.SearchTenantHit{{ID: "t1", Slug: "acme"}},
	}
	h := query.NewSearchHandler(idx)
	view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludeTenants: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(view.Tenants) != 1 || len(view.Persons) != 0 {
		t.Errorf("rows wrong: %+v", view)
	}
	if idx.personsCalls.Load() != 0 {
		t.Errorf("persons called when not requested")
	}
}

func TestSearch_BothCategories_ParallelFanout(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{
		personsRows: []query.SearchPersonHit{{ID: "p1"}},
		tenantsRows: []query.SearchTenantHit{{ID: "t1"}},
	}
	h := query.NewSearchHandler(idx)
	view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: true, IncludeTenants: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(view.Persons) != 1 || len(view.Tenants) != 1 {
		t.Errorf("rows wrong: %+v", view)
	}
}

func TestSearch_PersonsDeadlineExceeded_HasPartial(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{personsErr: context.DeadlineExceeded, tenantsRows: []query.SearchTenantHit{{ID: "t1"}}}
	h := query.NewSearchHandler(idx)
	view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: true, IncludeTenants: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !view.HasPartial {
		t.Errorf("HasPartial = false, want true")
	}
	if len(view.Tenants) != 1 {
		t.Errorf("tenants should still populate; got %+v", view)
	}
}

func TestSearch_TenantsDeadlineExceeded_HasPartial(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{tenantsErr: context.DeadlineExceeded, personsRows: []query.SearchPersonHit{{ID: "p1"}}}
	h := query.NewSearchHandler(idx)
	view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: true, IncludeTenants: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !view.HasPartial {
		t.Errorf("HasPartial = false, want true")
	}
}

func TestSearch_PersonsError_Bubbles(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("persons boom")
	idx := &fakeSearchIndex{personsErr: sentinel}
	h := query.NewSearchHandler(idx)
	_, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: true})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestSearch_TenantsError_Bubbles(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("tenants boom")
	idx := &fakeSearchIndex{tenantsErr: sentinel}
	h := query.NewSearchHandler(idx)
	_, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludeTenants: true})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestSearch_LimitDefaultsAndIsCapped(t *testing.T) {
	t.Parallel()
	// The index is asked for one more than the limit, to learn whether the category was cut.
	for asked, want := range map[int]int32{0: 6, -3: 6, 7: 8, 9999: 21} {
		idx := &fakeSearchIndex{}
		_, err := query.NewSearchHandler(idx).Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: true, PerCategoryLimit: asked})
		if err != nil {
			t.Fatalf("limit=%d: %v", asked, err)
		}
		if idx.personsLimit != want {
			t.Errorf("limit=%d: index got %d, want %d", asked, idx.personsLimit, want)
		}
	}
}

// ----- CachedSearchHandler ------------------------------------------------

func TestCachedSearch_RejectsShortQuery(t *testing.T) {
	t.Parallel()
	inner := query.NewSearchHandler(&fakeSearchIndex{})
	hc := newHybridCacheForTest(t)
	h := query.NewCachedSearchHandler(inner, hc)
	_, err := h.Handle(t.Context(), query.SearchQuery{Q: "a"})
	if !errors.Is(err, query.ErrSearchQueryTooShort) {
		t.Fatalf("err = %v, want ErrSearchQueryTooShort", err)
	}
}

func TestCachedSearch_HappyPath_CachesView(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{personsRows: []query.SearchPersonHit{{ID: "p1"}}}
	inner := query.NewSearchHandler(idx)
	hc := newHybridCacheForTest(t)
	h := query.NewCachedSearchHandler(inner, hc)

	q := query.SearchQuery{Q: "acme", IncludePersons: true, PerCategoryLimit: 5}
	view, err := h.Handle(t.Context(), q)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(view.Persons) != 1 {
		t.Errorf("persons len = %d", len(view.Persons))
	}
	hc.L1.Wait()
	// Second identical call — cache hit; SearchPersons must not be called again.
	if _, err := h.Handle(t.Context(), q); err != nil {
		t.Fatalf("Handle 2: %v", err)
	}
	if got := idx.personsCalls.Load(); got != 1 {
		t.Errorf("personsCalls = %d, want 1 (cache hit)", got)
	}
}

// A cached answer for one set of categories is never served to a caller asking for another:
// the categories are what the caller is authorised for.
func TestCachedSearch_CacheDoesNotCrossCategories(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{
		personsRows: []query.SearchPersonHit{{ID: "p1"}},
		tenantsRows: []query.SearchTenantHit{{ID: "t1"}},
	}
	hc := newHybridCacheForTest(t)
	h := query.NewCachedSearchHandler(query.NewSearchHandler(idx), hc)

	for _, c := range []struct{ persons, tenants bool }{{true, true}, {true, false}, {false, true}} {
		view, err := h.Handle(t.Context(), query.SearchQuery{Q: "acme", IncludePersons: c.persons, IncludeTenants: c.tenants})
		if err != nil {
			t.Fatalf("Handle %+v: %v", c, err)
		}
		if (len(view.Persons) == 1) != c.persons || (len(view.Tenants) == 1) != c.tenants {
			t.Errorf("asked %+v, got %d persons and %d tenants", c, len(view.Persons), len(view.Tenants))
		}
		hc.L1.Wait()
	}
}

// A timed-out search answers what it has but is not cached.
func TestCachedSearch_PartialResultIsNotCached(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{personsErr: context.DeadlineExceeded}
	h := query.NewCachedSearchHandler(query.NewSearchHandler(idx), newHybridCacheForTest(t))

	q := query.SearchQuery{Q: "acme", IncludePersons: true}
	for range 2 {
		view, err := h.Handle(t.Context(), q)
		if err != nil || !view.HasPartial {
			t.Fatalf("view = %+v, err = %v; want partial, nil", view, err)
		}
	}
	if got := idx.personsCalls.Load(); got != 2 {
		t.Errorf("personsCalls = %d, want 2", got)
	}
}

func TestSearch_RejectsTooLongAQueryByCharacters(t *testing.T) {
	t.Parallel()
	h := query.NewSearchHandler(&fakeSearchIndex{})
	_, err := h.Handle(t.Context(), query.SearchQuery{Q: strings.Repeat("क", 101)})
	require.ErrorIs(t, err, query.ErrSearchQueryTooLong)
	_, err = h.Handle(t.Context(), query.SearchQuery{Q: strings.Repeat("क", 100)})
	require.NoError(t, err)
}

// A cut category says so: the handler reads one row past the limit and drops it.
func TestSearch_SaysWhenACategoryIsCut(t *testing.T) {
	t.Parallel()
	idx := &fakeSearchIndex{
		personsRows: make([]query.SearchPersonHit, 3),
		tenantsRows: make([]query.SearchTenantHit, 2),
	}
	view, err := query.NewSearchHandler(idx).Handle(t.Context(), query.SearchQuery{
		Q: "ra", PerCategoryLimit: 2, IncludePersons: true, IncludeTenants: true,
	})
	require.NoError(t, err)
	require.Equal(t, int32(3), idx.personsLimit)
	require.Len(t, view.Persons, 2)
	require.True(t, view.PersonsHasMore)
	require.Len(t, view.Tenants, 2)
	require.False(t, view.TenantsHasMore)
}
