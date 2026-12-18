//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds leads as the schema owner (600 of them in one statement, with the owner and the
// created time set directly); the repository inserts one aggregate at a time.

package adapters_test

import (
	"strings"
	"testing"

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

// A name search under any sort is the same list as the company's walk of that sort cut to the names that start with the
// text: every sort and direction, paged to its end, with ties and nulls in the way. The oracle is the database's own order
// of the unfiltered read (the name search reads the matches through the name index and orders them itself).
func TestLeadList_NameSearchIsTheCompanysOrderCutToTheMatches(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := uuid.New()
	members := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	book := seedSortedLeadsNamed(t, tid, members, []string{"Anil", "anil", "ANIL", "Ánil", "Anu", "Bina", "Chetan", "an", "Dev", "Ṭeja"})
	require.NotEmpty(t, book)
	tctx := withTenantCtxFromString(t.Context(), tid.String())
	walk := func(f crmlead.ListFilter, sort listquery.Sort, kind pagination.ValueKind) (ids []string, names map[string]string) {
		names = map[string]string{}
		var cursor pagination.Cursor
		for pages := 0; ; pages++ {
			require.Less(t, pages, 80, "the cursor never ends")
			page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), f, sort, cursor, 3)
			require.NoError(t, err)
			for _, it := range page.Items {
				ids = append(ids, it.Lead.ID().String())
				names[it.Lead.ID().String()] = it.Lead.Profile().ContactName
			}
			if !page.HasMore {
				return ids, names
			}
			cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid.String()), sort.String(), kind)
			require.NoError(t, err)
		}
	}
	owners := map[string]crmlead.OwnerFilter{
		"company":             {},
		"a member":            {Restricted: true, Members: []string{members[0].String()}},
		"two members + pool":  {Restricted: true, Members: []string{members[0].String(), members[1].String()}, Pool: true},
		"the pool alone":      {Restricted: true, Pool: true},
		"a member's team too": {Restricted: true, Members: []string{members[1].String(), members[2].String()}},
	}
	for name, owner := range owners {
		for _, s := range leadSortKinds {
			t.Run(name+"/"+s.sort.String(), func(t *testing.T) {
				t.Parallel()
				whole, names := walk(crmlead.ListFilter{Owner: owner}, s.sort, s.kind)
				var want []string
				for _, id := range whole {
					if strings.HasPrefix(strings.ToLower(strings.TrimSpace(names[id])), "an") {
						want = append(want, id)
					}
				}
				require.NotEmpty(t, want, "the seed holds leads of this scope that start with the text")
				got, _ := walk(crmlead.ListFilter{Owner: owner, NameQuery: "an"}, s.sort, s.kind)
				require.Equal(t, want, got)
			})
		}
	}
}

// A name that starts more of the caller's leads than a read can take is refused (type more of it), under every sort but the
// name sorts, which walk the name index in order and need no cap. The count is of the caller's own leads: a scoped caller
// whose few leads match a text that starts hundreds in the company gets the page.
func TestLeadList_NameSearchTooBroadForTheCallersOwnLeads(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid, mine := uuid.New(), uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, assignee_membership_id)
		SELECT gen_random_uuid(), $1, 'new', 'warm', CASE WHEN g <= 3 THEN 'Bulk mine ' || g ELSE 'Bulk ' || g END,
		       '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
		       CASE WHEN g <= 3 THEN $2::uuid END
		FROM generate_series(1, 1500) g`, tid, mine)
	require.NoError(t, err)
	tctx := withTenantCtxFromString(ctx, tid.String())
	list := func(f crmlead.ListFilter, sort string) (pagination.Page[crmlead.Listed], error) {
		key, dir, _ := strings.Cut(sort, ":")
		return repo.ListSorted(tctx, tenant.ID(tid.String()), f, listquery.Sort{Key: key, Dir: listquery.Dir(dir)}, pagination.Cursor{}, 50)
	}
	company := crmlead.ListFilter{NameQuery: "bulk"}
	for _, sort := range []string{"created:desc", "created:asc", "last_contacted:desc", "next_follow_up:asc", "temperature:desc"} {
		_, err := list(company, sort)
		require.ErrorIs(t, err, crmlead.ErrNameSearchTooBroad, sort)
	}
	for _, sort := range []string{"name:asc", "name:desc"} {
		page, err := list(company, sort)
		require.NoError(t, err, sort)
		require.Len(t, page.Items, 50, sort)
		require.True(t, page.HasMore, sort)
	}
	scoped := crmlead.ListFilter{NameQuery: "bulk", Owner: crmlead.OwnerFilter{Restricted: true, Members: []string{mine.String()}}}
	page, err := list(scoped, "created:desc")
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	for _, it := range page.Items {
		require.True(t, strings.HasPrefix(it.Lead.Profile().ContactName, "Bulk mine "))
	}
}
