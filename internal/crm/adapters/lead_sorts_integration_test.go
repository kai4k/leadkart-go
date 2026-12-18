//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds leads with their projection columns (last_contacted_at,
// next_follow_up_at) set directly; the events that fill them in production are tested in
// lead_projection_integration_test.go.

package adapters_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type sortedLead struct {
	id                  uuid.UUID
	name, temp          string
	city, stage         string // city: as typed (the filter matches its key); stage: new, contacted or lost
	created             time.Time
	contacted, followUp *time.Time
	assignee            *uuid.UUID
}

func (l sortedLead) rank() int {
	return map[string]int{"hot": 3, "warm": 2, "cold": 1, "dead": 0}[l.temp]
}

// the order each offered sort promises, written out apart from the SQL: nulls in one block (first or last),
// ties broken by id in the sort's direction
func sortedOrder(key string, desc, nullsFirst bool) func(a, b sortedLead) int {
	dir := func(c int) int {
		if desc {
			return -c
		}
		return c
	}
	byID := func(a, b sortedLead) int { return dir(strings.Compare(a.id.String(), b.id.String())) }
	nullable := func(get func(sortedLead) *time.Time) func(a, b sortedLead) int {
		return func(a, b sortedLead) int {
			x, y := get(a), get(b)
			switch {
			case x != nil && y != nil:
				if c := x.Compare(*y); c != 0 {
					return dir(c)
				}
			case x == nil && y == nil:
			case (x == nil) == nullsFirst:
				return -1
			default:
				return 1
			}
			return byID(a, b)
		}
	}
	switch key {
	case "created":
		return func(a, b sortedLead) int {
			if c := a.created.Compare(b.created); c != 0 {
				return dir(c)
			}
			return byID(a, b)
		}
	case "last_contacted":
		return nullable(func(l sortedLead) *time.Time { return l.contacted })
	case "next_follow_up":
		return nullable(func(l sortedLead) *time.Time { return l.followUp })
	case "name":
		return func(a, b sortedLead) int {
			if c := cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)); c != 0 {
				return dir(c)
			}
			return byID(a, b)
		}
	default: // temperature:desc, newest first within a rank
		return func(a, b sortedLead) int {
			if c := cmp.Compare(b.rank(), a.rank()); c != 0 {
				return c
			}
			if c := b.created.Compare(a.created); c != 0 {
				return c
			}
			return strings.Compare(b.id.String(), a.id.String())
		}
	}
}

func seedSortedLeads(t *testing.T, tid uuid.UUID, members []uuid.UUID) []sortedLead {
	t.Helper()
	return seedSortedLeadsNamed(t, tid, members, []string{"Anil", "anil", "Bina", "Chetan", "Chetan", "Dev", "Esha", "Farid"})
}

// seedSortedLeadsNamed seeds the book with these names, cycled (a name that repeats is a tie on the name sort).
func seedSortedLeadsNamed(t *testing.T, tid uuid.UUID, members []uuid.UUID, names []string) []sortedLead {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = $1", Args: []any{tid}})
	base := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	at := func(h int) *time.Time { x := base.Add(time.Duration(h) * time.Hour); return &x }
	temps := []string{"hot", "warm", "cold", "dead"}
	var out []sortedLead
	for i := range 31 {
		l := sortedLead{id: uuid.New(), name: names[i%len(names)], temp: temps[i%4], created: *at(i % 9), // created ties
			city: []string{"Pune", " mumbai", "DELHI", "Agra", "Pune"}[i%5], stage: []string{"new", "contacted", "lost"}[i%3]}
		if i%3 != 0 {
			l.contacted = at(100 + i%7) // contacted ties
		}
		if i%4 < 2 {
			l.followUp = at(200 + i%5)
		}
		if i%5 != 0 { // every fifth is in the pool
			l.assignee = &members[i%len(members)]
		}
		out = append(out, l)
		_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at,
				last_contacted_at, next_follow_up_at, assignee_membership_id, city)
			VALUES ($1, $2, $10, $3, $4, $5, $6, $7, $8, $9, $11)`,
			l.id, tid, l.temp, l.name, fmt.Sprintf("+9198%08d", i),
			l.created, l.contacted, l.followUp, l.assignee, l.stage, l.city)
		require.NoError(t, err)
	}
	return out
}

var leadSortKinds = []struct {
	sort listquery.Sort
	kind pagination.ValueKind
	null bool // a nullable sort, and whether nulls come first
	nf   bool
}{
	{listquery.Sort{Key: "created", Dir: listquery.Desc}, pagination.ValueTime, false, false},
	{listquery.Sort{Key: "created", Dir: listquery.Asc}, pagination.ValueTime, false, false},
	{listquery.Sort{Key: "last_contacted", Dir: listquery.Desc}, pagination.ValueTime.Nullable(), true, false},
	{listquery.Sort{Key: "last_contacted", Dir: listquery.Asc}, pagination.ValueTime.Nullable(), true, true},
	{listquery.Sort{Key: "next_follow_up", Dir: listquery.Asc}, pagination.ValueTime.Nullable(), true, false},
	{listquery.Sort{Key: "name", Dir: listquery.Asc}, pagination.ValueText, false, false},
	{listquery.Sort{Key: "name", Dir: listquery.Desc}, pagination.ValueText, false, false},
	{listquery.Sort{Key: "temperature", Dir: listquery.Desc}, pagination.ValueTimeNum, false, false},
}

// Every offered sort lists the same leads in the order it promises, and its pages (cursor to cursor, with
// ties on the sort value and null blocks in the way) concatenate to that order: for the company, for one
// member, for a team, and for a team with the pool.
func TestLeadSorts_OrderAndPagesAgree(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	members := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	book := seedSortedLeads(t, tid, members)
	tctx := withTenantCtxFromString(t.Context(), tid.String())

	owners := []struct {
		name  string
		owner crmlead.OwnerFilter
		has   func(sortedLead) bool
	}{
		{"company", crmlead.OwnerFilter{}, func(sortedLead) bool { return true }},
		{"one member", crmlead.OwnerFilter{Restricted: true, Members: []string{members[0].String()}},
			func(l sortedLead) bool { return l.assignee != nil && *l.assignee == members[0] }},
		{"a team", crmlead.OwnerFilter{Restricted: true, Members: []string{members[0].String(), members[1].String()}},
			func(l sortedLead) bool { return l.assignee != nil && *l.assignee != members[2] }},
		{"a team and the pool", crmlead.OwnerFilter{Restricted: true, Members: []string{members[1].String(), members[2].String()}, Pool: true},
			func(l sortedLead) bool { return l.assignee == nil || *l.assignee != members[0] }},
	}
	for _, s := range leadSortKinds {
		for _, o := range owners {
			t.Run(s.sort.String()+"/"+o.name, func(t *testing.T) {
				t.Parallel()
				var want []sortedLead
				for _, l := range book {
					if o.has(l) {
						want = append(want, l)
					}
				}
				slices.SortFunc(want, sortedOrder(s.sort.Key, s.sort.Desc(), s.null && s.nf))
				var got []uuid.UUID
				var cursor pagination.Cursor
				for pages := 0; ; pages++ {
					require.Less(t, pages, 50, "the cursor never ends")
					page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), crmlead.ListFilter{Owner: o.owner}, s.sort, cursor, 4)
					require.NoError(t, err)
					for _, it := range page.Items {
						got = append(got, uuid.MustParse(it.Lead.ID().String()))
					}
					if !page.HasMore {
						break
					}
					cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), s.sort.String(), s.kind)
					require.NoError(t, err)
				}
				wantIDs := make([]uuid.UUID, len(want))
				for i, l := range want {
					wantIDs[i] = l.id
				}
				require.Equal(t, wantIDs, got)
			})
		}
	}
}

// A page that ends inside the null block, or exactly at its edge, continues from the right row: the
// never-contacted block follows the contacted leads on last_contacted:desc and comes before them on :asc.
func TestLeadSorts_PagesAcrossTheNullBoundary(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	members := []uuid.UUID{uuid.New()}
	book := seedSortedLeads(t, tid, members)
	tctx := withTenantCtxFromString(t.Context(), tid.String())
	contacted := 0
	for _, l := range book {
		if l.contacted != nil {
			contacted++
		}
	}
	require.NotZero(t, contacted)
	require.Less(t, contacted, len(book))

	for _, tc := range []struct {
		sort       listquery.Sort
		nullsFirst bool
		pageSize   int
	}{
		{listquery.Sort{Key: "last_contacted", Dir: listquery.Desc}, false, contacted},     // a page ends on the edge
		{listquery.Sort{Key: "last_contacted", Dir: listquery.Desc}, false, contacted + 2}, // and one inside the nulls
		{listquery.Sort{Key: "last_contacted", Dir: listquery.Asc}, true, len(book) - contacted},
		{listquery.Sort{Key: "last_contacted", Dir: listquery.Asc}, true, len(book) - contacted - 1},
	} {
		page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), crmlead.ListFilter{}, tc.sort, pagination.Cursor{}, tc.pageSize)
		require.NoError(t, err)
		require.Len(t, page.Items, tc.pageSize, "%s page of %d", tc.sort, tc.pageSize)
		require.True(t, page.HasMore)
		cursor, err := pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), tc.sort.String(), pagination.ValueTime.Nullable())
		require.NoError(t, err)
		rest, err := repo.ListSorted(tctx, tenant.ID(tid.String()), crmlead.ListFilter{}, tc.sort, cursor, 100)
		require.NoError(t, err)
		require.Len(t, rest.Items, len(book)-tc.pageSize, "%s: the rest after a page of %d", tc.sort, tc.pageSize)
		seen := map[string]bool{}
		for _, it := range append(page.Items, rest.Items...) {
			require.False(t, seen[it.Lead.ID().String()], "a lead repeated across the pages")
			seen[it.Lead.ID().String()] = true
		}
		require.Equal(t, tc.nullsFirst, page.Items[0].LastContactedAt.IsZero(), "%s: which block comes first", tc.sort)
	}
}

// A team's list, read one member at a time and merged in Go, is in exactly the order Postgres gives the
// same list read as the whole company: every sort and direction, paged to its end, over names that differ
// in case, carry accents or are Devanagari, with equal names, equal times and nulls. The oracle is the
// database's own order of the company read, not a model written here.
func TestLeadSorts_TeamMergeOrdersAsPostgresDoes(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	members := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	book := seedSortedLeadsNamed(t, tid, members, []string{
		"Anil", "anil", "ANIL", "Ánil", "ánil", "Éric", "eric", "Zoë", "zoe", "Ñandu",
		"अनिल", "आशा", "अनिल", "इंदु", "अ", "अनि", "Ṭeja", "aníl",
	})
	tctx := withTenantCtxFromString(t.Context(), tid.String())
	walk := func(owner crmlead.OwnerFilter, sort listquery.Sort, kind pagination.ValueKind) []string {
		var ids []string
		var cursor pagination.Cursor
		for pages := 0; ; pages++ {
			require.Less(t, pages, 60, "the cursor never ends")
			page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), crmlead.ListFilter{Owner: owner}, sort, cursor, 3)
			require.NoError(t, err)
			for _, it := range page.Items {
				ids = append(ids, it.Lead.ID().String())
			}
			if !page.HasMore {
				return ids
			}
			cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), sort.String(), kind)
			require.NoError(t, err)
		}
	}
	for _, s := range leadSortKinds {
		team := map[uuid.UUID]bool{members[0]: true, members[1]: true}
		whole := walk(crmlead.OwnerFilter{}, s.sort, s.kind)
		require.Len(t, whole, len(book))
		inTeam := map[string]bool{}
		for _, l := range book {
			if (l.assignee != nil && team[*l.assignee]) || l.assignee == nil {
				inTeam[l.id.String()] = true
			}
		}
		var want []string
		for _, id := range whole {
			if inTeam[id] {
				want = append(want, id)
			}
		}
		got := walk(crmlead.OwnerFilter{Restricted: true, Members: []string{members[0].String(), members[1].String()}, Pool: true}, s.sort, s.kind)
		require.Equal(t, want, got, "%s: the merged team list (two members and the pool) is not the company's order", s.sort)
	}
}

// Several cities, several stages, or both are read one value at a time and merged (the plan gate holds each read to its own index in the
// sort's order, TestLeadSorts_PlansReadTheirIndex): every sort lists exactly the leads the filter names, in the order it promises, and its
// pages concatenate to that order across the values' reads, the null blocks and the ties of the sort value included.
func TestLeadSorts_SeveralCitiesAndStagesAreMergedAndPaged(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	members := []uuid.UUID{uuid.New(), uuid.New()}
	book := seedSortedLeads(t, tid, members)
	tctx := withTenantCtxFromString(t.Context(), tid.String())

	filters := []struct {
		name   string
		filter crmlead.ListFilter
		has    func(sortedLead) bool
	}{
		{"three cities, as typed in any case", crmlead.ListFilter{Cities: []string{"PUNE", "mumbai ", "Delhi"}},
			func(l sortedLead) bool { return strings.ToLower(strings.TrimSpace(l.city)) != "agra" }},
		{"two stages", crmlead.ListFilter{Stages: []crmlead.Stage{crmlead.StageNew, crmlead.StageLost}},
			func(l sortedLead) bool { return l.stage != "contacted" }},
		{"two cities and two stages", crmlead.ListFilter{Cities: []string{"pune", "agra"}, Stages: []crmlead.Stage{crmlead.StageContacted, crmlead.StageLost}},
			func(l sortedLead) bool {
				return (l.city == "Pune" || l.city == "Agra") && (l.stage == "contacted" || l.stage == "lost")
			}},
		{"one city and a team", crmlead.ListFilter{Cities: []string{"pune"}, Owner: crmlead.OwnerFilter{Restricted: true, Members: []string{members[0].String()}, Pool: true}},
			func(l sortedLead) bool {
				return l.city == "Pune" && (l.assignee == nil || *l.assignee == members[0])
			}},
	}
	for _, s := range leadSortKinds {
		for _, f := range filters {
			t.Run(s.sort.String()+"/"+f.name, func(t *testing.T) {
				t.Parallel()
				var want []sortedLead
				for _, l := range book {
					if f.has(l) {
						want = append(want, l)
					}
				}
				require.NotEmpty(t, want)
				slices.SortFunc(want, sortedOrder(s.sort.Key, s.sort.Desc(), s.null && s.nf))
				var got []uuid.UUID
				var cursor pagination.Cursor
				for pages := 0; ; pages++ {
					require.Less(t, pages, 50, "the cursor never ends")
					page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), f.filter, s.sort, cursor, 3)
					require.NoError(t, err)
					for _, it := range page.Items {
						got = append(got, uuid.MustParse(it.Lead.ID().String()))
					}
					if !page.HasMore {
						break
					}
					cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), s.sort.String(), s.kind)
					require.NoError(t, err)
				}
				wantIDs := make([]uuid.UUID, len(want))
				for i, l := range want {
					wantIDs[i] = l.id
				}
				require.Equal(t, wantIDs, got)
			})
		}
	}
}
