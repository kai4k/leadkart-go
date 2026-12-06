package query_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// recordingSearcher records what the handler asked of the index.
type recordingSearcher struct {
	tenantID tenant.ID
	q        string
	limit    int
	within   query.Within
	hits     []query.MemberHit
	err      error
}

func (r *recordingSearcher) SearchCurrentMembers(_ context.Context, tenantID tenant.ID, q string, limit int, within query.Within) ([]query.MemberHit, error) {
	r.tenantID, r.q, r.limit, r.within = tenantID, q, limit, within
	return r.hits, r.err
}

// teamOf answers a fixed subtree, like the hierarchy reader of the composition root.
type teamOf struct {
	nodes []hierarchy.Node
	err   error
	asked string
}

func (t *teamOf) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	t.asked = id
	return t.nodes, t.err
}

const (
	reachSelf   = "aaaaaaaa-0000-0000-0000-000000000001"
	reachMate   = "aaaaaaaa-0000-0000-0000-000000000002"
	reachLeaver = "aaaaaaaa-0000-0000-0000-000000000003"
)

// ADR 0076 5.1 / W5: the picker offers only members the caller may assign to, so the reach the
// caller's permissions give (the lead scope of the CRM) bounds the search itself, never a filter on
// the page afterwards.
func TestSearchMembers_ReachBoundsTheSearch(t *testing.T) {
	t.Parallel()
	team := &teamOf{nodes: []hierarchy.Node{{ID: reachSelf, Active: true}, {ID: reachMate, Active: true, Depth: 1}, {ID: reachLeaver, Active: false, Depth: 1}}}
	cases := []struct {
		name       string
		reach      leadscope.Input
		team       *teamOf
		wantAnyone bool
		wantIDs    []string
	}{
		{"the whole company", leadscope.Input{MembershipID: reachSelf, All: true}, team, true, nil},
		{"a team: the caller and everyone under them", leadscope.Input{MembershipID: reachSelf, Team: true}, team, false, []string{reachSelf, reachMate, reachLeaver}},
		{"own only: the caller alone", leadscope.Input{MembershipID: reachSelf}, team, false, []string{reachSelf}},
		{"no usable identity: nobody", leadscope.Input{}, team, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idx := &recordingSearcher{}
			if _, err := query.NewSearchMembersHandler(idx, c.team).Handle(t.Context(), query.SearchMembersQuery{TenantID: testTenantID, Q: "ravi", Reach: c.reach}); err != nil {
				t.Fatalf("Handle: %v", err)
			}
			if got := idx.within.Unrestricted(); got != c.wantAnyone {
				t.Errorf("unrestricted = %v, want %v", got, c.wantAnyone)
			}
			if got := idx.within.IDs(); !slices.Equal(got, c.wantIDs) && (len(got) != 0 || len(c.wantIDs) != 0) {
				t.Errorf("ids = %v, want %v", got, c.wantIDs)
			}
		})
	}
}

// The zero query reaches nobody (fail closed); a team that cannot be read is an error, never a
// silent downgrade, and the index is not asked.
func TestSearchMembers_ZeroReachFindsNobodyAndAFailedTeamReadIsAnError(t *testing.T) {
	t.Parallel()
	idx := &recordingSearcher{}
	if _, err := query.NewSearchMembersHandler(idx, &teamOf{}).Handle(t.Context(), query.SearchMembersQuery{TenantID: testTenantID, Q: "ravi"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if idx.within.Unrestricted() || len(idx.within.IDs()) != 0 {
		t.Errorf("a query with no reach searched %+v, want nobody", idx.within)
	}
	if zero := (query.Within{}); zero.Unrestricted() {
		t.Error("the zero Within is unrestricted: it must search nobody")
	}
	boom := errors.New("tree boom")
	idx = &recordingSearcher{}
	_, err := query.NewSearchMembersHandler(idx, &teamOf{err: boom}).Handle(t.Context(), query.SearchMembersQuery{
		TenantID: testTenantID, Q: "ravi", Reach: leadscope.Input{MembershipID: reachSelf, Team: true}})
	if !errors.Is(err, boom) || idx.q != "" {
		t.Errorf("err = %v, index asked %q: want the tree error and no search", err, idx.q)
	}
}

func TestSearchMembers_ValidatesAndClampsBeforeTheIndexIsAsked(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		q         string
		limit     int
		wantErr   error
		wantQ     string
		wantLimit int
	}{
		{"too short", "a", 0, query.ErrMemberSearchQueryTooShort, "", 0},
		{"blank after trim", "     ", 0, query.ErrMemberSearchQueryTooShort, "", 0},
		{"one character padded with spaces", "  a  ", 0, query.ErrMemberSearchQueryTooShort, "", 0},
		{"too long", strings.Repeat("a", 101), 0, query.ErrMemberSearchQueryTooLong, "", 0},
		{"exactly 100 characters", strings.Repeat("a", 100), 0, nil, strings.Repeat("a", 100), 10},
		{"100 multi-byte characters are 100, not 300", strings.Repeat("र", 100), 0, nil, strings.Repeat("र", 100), 10},
		{"trimmed, default limit", "  ravi  ", 0, nil, "ravi", 10},
		{"limit over the cap is 20", "ravi", 500, nil, "ravi", 20},
		{"negative limit is the default", "ravi", -3, nil, "ravi", 10},
		{"limit 7 stands", "ravi", 7, nil, "ravi", 7},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idx := &recordingSearcher{}
			got, err := query.NewSearchMembersHandler(idx, nil).Handle(t.Context(), query.SearchMembersQuery{TenantID: testTenantID, Q: c.q, Limit: c.limit})
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if c.wantErr != nil {
				if idx.q != "" {
					t.Errorf("a refused query still reached the index: %q", idx.q)
				}
				return
			}
			if idx.q != c.wantQ || idx.limit != c.wantLimit || idx.tenantID != testTenantID {
				t.Errorf("index asked (%q, %d, %s), want (%q, %d, %s)", idx.q, idx.limit, idx.tenantID, c.wantQ, c.wantLimit, testTenantID)
			}
			if got == nil {
				t.Error("no match must be an empty list, never nil")
			}
		})
	}
}

func TestSearchMembers_ZeroTenantAndIndexFailureAreErrors(t *testing.T) {
	t.Parallel()
	if _, err := query.NewSearchMembersHandler(&recordingSearcher{}, nil).Handle(t.Context(), query.SearchMembersQuery{Q: "ravi"}); err == nil {
		t.Error("a zero tenant was accepted")
	}
	boom := errors.New("boom")
	if _, err := query.NewSearchMembersHandler(&recordingSearcher{err: boom}, nil).Handle(t.Context(), query.SearchMembersQuery{TenantID: testTenantID, Q: "ravi"}); !errors.Is(err, boom) {
		t.Errorf("err = %v, want it to wrap the index error", err)
	}
	defer func() {
		if recover() == nil {
			t.Error("a nil index did not panic")
		}
	}()
	_ = query.NewSearchMembersHandler(nil, nil) // arch-test:ignore-err - panic check
}
