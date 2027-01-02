package query_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/common/postaladdress"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"slices"
	"strings"
	"testing"
	"time"
)

// recordingSearcher records what the handler asked of the index.
type recordingSearcher struct {
	tenantID tenancy.ID
	q        string
	limit    int
	within   query.Within
	hits     []query.MemberHit
	err      error
}

func (r *recordingSearcher) SearchCurrentMembers(_ context.Context, tenantID tenancy.ID, q string, limit int, within query.Within) ([]query.MemberHit, error) {
	r.tenantID, r.q, r.limit, r.within = tenantID, q, limit, within
	return r.hits, r.err
}

// teamOf answers a fixed subtree, like the hierarchy reader of the composition root.
type teamOf struct {
	nodes []hierarchy.Node
	up    []hierarchy.Node
	under map[string][]hierarchy.Node
	err   error
	asked string
}

func (t *teamOf) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	t.asked = id
	if n, ok := t.under[id]; ok {
		return n, t.err
	}
	return t.nodes, t.err
}

func (t *teamOf) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return t.up, t.err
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
	team := &teamOf{nodes: []hierarchy.Node{{ID: reachSelf}, {ID: reachMate, Depth: 1}, {ID: reachLeaver, Left: true, Depth: 1}}}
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

// ADR 0076 W5: for a task the picker offers the caller, their team and the colleagues under the
// same manager, never the manager.
func TestSearchMembers_ForATaskOffersTeamAndColleagues(t *testing.T) {
	t.Parallel()
	const boss, peer = "aaaaaaaa-0000-0000-0000-000000000004", "aaaaaaaa-0000-0000-0000-000000000005"
	team := &teamOf{
		up: []hierarchy.Node{{ID: boss, Depth: 1}},
		under: map[string][]hierarchy.Node{
			reachSelf: {{ID: reachSelf}, {ID: reachMate, Depth: 1}},
			boss:      {{ID: boss}, {ID: reachSelf, Depth: 1}, {ID: peer, Depth: 1}},
		},
	}
	idx := &recordingSearcher{}
	q := query.SearchMembersQuery{TenantID: testTenantID, Q: "ravi", ForTask: true, Reach: leadscope.Input{MembershipID: reachSelf}}
	if _, err := query.NewSearchMembersHandler(idx, team).Handle(t.Context(), q); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got := slices.Sorted(slices.Values(idx.within.IDs()))
	if want := []string{reachSelf, reachMate, peer}; idx.within.Unrestricted() || !slices.Equal(got, want) {
		t.Errorf("ids = %v, want %v", got, want)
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
}

// fixtures_test.go — shared domain-aggregate builders for query handler
// unit tests. Each helper constructs a fresh aggregate; no shared state,
// so t.Parallel-safe without sync primitives (ADR 0062, TDL canon §6).

// testNow is a fixed clock shared across the query-test corpus.
var testNow = time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC)

// Canonical IDs shared across the suite; constants keep cmp.Diff stable.
const (
	testTenantID      = tenancy.ID("11111111-1111-1111-1111-111111111111")
	testTenantSlugStr = "acme-pharma"
	testPersonID      = person.ID("22222222-2222-2222-2222-222222222222")
	testMembershipID  = memberid.ID("33333333-3333-3333-3333-333333333333")
	testRoleID        = role.ID("44444444-4444-4444-4444-444444444444")
	testEdgeID        = rolehierarchy.ID("55555555-5555-5555-5555-555555555555")
	testRequestID     = permissionrequest.ID("66666666-6666-6666-6666-666666666666")
	testParentRoleID  = role.ID("77777777-7777-7777-7777-777777777777")
	testApproverID    = memberid.ID("88888888-8888-8888-8888-888888888888")
	testEmail         = "alice@example.test"
)

// mustEmail constructs an email.Address or fails the test.
func mustEmail(t *testing.T, raw string) email.Address {
	t.Helper()
	a, err := email.New(raw)
	if err != nil {
		t.Fatalf("email.New(%q): %v", raw, err)
	}
	return a
}

// mustSlug constructs a slug.Slug or fails the test.
func mustSlug(t *testing.T, raw string) slug.Slug {
	t.Helper()
	s, err := slug.New(raw)
	if err != nil {
		t.Fatalf("slug.New(%q): %v", raw, err)
	}
	return s
}

// newPerson builds a canonical Person for projection tests.
func newPerson(t *testing.T) *person.Person {
	t.Helper()
	p, err := person.New(testPersonID, mustEmail(t, testEmail), "Alice", "Liddell", testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	return p
}

// newPersonAt builds a Person with caller-specified ID, email, and names.
func newPersonAt(t *testing.T, id person.ID, mailAddr, first, last string) *person.Person {
	t.Helper()
	p, err := person.New(id, mustEmail(t, mailAddr), first, last, testNow)
	if err != nil {
		t.Fatalf("person.New(%s): %v", id, err)
	}
	return p
}

// newMembership builds an Active Membership (JoinedAt=testNow) for the given tenant + person.
func newMembership(t *testing.T, id memberid.ID, personID person.ID, tenantID tenancy.ID) *membership.Membership {
	t.Helper()
	m, err := membership.New(id, personID, tenantID, memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("membership.New(%s): %v", id, err)
	}
	return m
}

// newRole builds a role with HierarchyLevelDefault, isSystemDefault=false, isSuperAdmin=false.
func newRole(t *testing.T, id role.ID, tenantID tenancy.ID, name string) *role.Role {
	t.Helper()
	r, err := role.New(id, tenantID, name, false, role.HierarchyLevelDefault, false, testNow)
	if err != nil {
		t.Fatalf("role.New(%s): %v", id, err)
	}
	return r
}

// newTenant builds a minimal Tenant (no statutory/contact/settings/prefs).
func newTenant(t *testing.T, id tenancy.ID, slugStr string) *tenant.Tenant {
	t.Helper()
	tn, err := tenant.New(id, mustSlug(t, slugStr), "Acme Pharma Pvt Ltd", "Acme Pharma", mustEmail(t, faketest.New(t).Email("admin")), testNow)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	return tn
}

// newFullyPopulatedTenant builds a Tenant with all VOs set for projection round-trip tests.
func newFullyPopulatedTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	tn := newTenant(t, testTenantID, testTenantSlugStr)

	// Statutory — valid PAN/GST (position-4 = P = Individual).
	p, err := pan.New("ABCPE1234F")
	if err != nil {
		t.Fatalf("pan.New: %v", err)
	}
	g, err := gst.New("29ABCPE1234F1Z5")
	if err != nil {
		t.Fatalf("gst.New: %v", err)
	}
	stat, err := tenant.NewStatutory(g, p)
	if err != nil {
		t.Fatalf("tenant.NewStatutory: %v", err)
	}
	if err := tn.UpdateStatutory(stat, testNow); err != nil {
		t.Fatalf("UpdateStatutory: %v", err)
	}

	// AdminContact.
	ph, err := phone.New("+919999999999")
	if err != nil {
		t.Fatalf("phone.New: %v", err)
	}
	addr, err := postaladdress.New("12 MG Road", "Bengaluru", "Bengaluru Urban", "Karnataka", "KA", "560001")
	if err != nil {
		t.Fatalf("postaladdress.New: %v", err)
	}
	ac := tenant.NewAdminContact(ph, addr)
	if err := tn.UpdateAdminContact(ac, testNow); err != nil {
		t.Fatalf("UpdateAdminContact: %v", err)
	}

	// Settings.
	policy, err := tenant.NewPasswordPolicy(14, true, true, true, false, 8, 20)
	if err != nil {
		t.Fatalf("NewPasswordPolicy: %v", err)
	}
	if err := tn.UpdateSettings(tenant.NewSettings(policy), testNow); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	// Prefs.
	prefs, err := tenant.NewDisplayPreferences("en-IN", "Asia/Kolkata", "DD-MMM-YYYY", "INR")
	if err != nil {
		t.Fatalf("NewDisplayPreferences: %v", err)
	}
	if err := tn.UpdateDisplayPreferences(prefs, testNow); err != nil {
		t.Fatalf("UpdateDisplayPreferences: %v", err)
	}
	return tn
}
