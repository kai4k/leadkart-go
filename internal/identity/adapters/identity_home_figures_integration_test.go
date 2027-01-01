//go:build integration

// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
// arch-test:sql-contract — the Home reads of identity (identity_home_figures.sql), run on real Postgres under RLS.

package adapters_test

import (
	"crypto/md5"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

func TestHomeFacts_MembersAndNames(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tn, other := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()

	seed := func(tid tenancy.ID, first, last string, active bool) (memberid.ID, string) {
		t.Helper()
		base := newPerson(t, "hf-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: last,
			IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tid, memberid.ID(""), testNow)
		require.NoError(t, err)
		if !active {
			require.NoError(t, m.MarkLeft("left", membership.HandoverPlan{}, testNow))
		}
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m))
		return m.ID(), p.ID().String()
	}
	asha, ashaPerson := seed(tn, "Asha", "Rao", true)
	seed(tn, "Bob", "Active", true)
	leaver, _ := seed(tn, "Vikram", "Leaver", false)
	foreign, _ := seed(other, "Eve", "Elsewhere", true)

	names, err := facts.MemberNames(t.Context(), tenancy.ID(tn.String()), []string{asha.String(), leaver.String(), foreign.String(), ids.NewV7().String()})
	require.NoError(t, err)
	require.Len(t, names, 2, "a leaver still resolves; another company's member and an unknown id do not")
	require.Equal(t, "Asha Rao", names[asha.String()].Name)
	require.Equal(t, ashaPerson, names[asha.String()].PersonID)
	require.Equal(t, "Vikram Leaver", names[leaver.String()].Name)

	active, err := facts.ActiveMembers(t.Context(), tenancy.ID(tn.String()))
	require.NoError(t, err)
	require.EqualValues(t, 2, active, "Asha and Bob; the leaver is inactive")
}

// seedRealisticPeople fills a company of 3,000 members (a tenth of them gone) beside twenty
// others of 200, with their persons, as the schema owner, and gathers the planner statistics as
// the owner does (the application role does not own the tables, and PostgreSQL then skips its
// ANALYZE with only a warning). The rows go away with the test. It returns five of the
// company's membership ids, the names a Home row asks for.
func seedRealisticPeople(t *testing.T, tid string) []string {
	t.Helper()
	ctx := t.Context()
	owner := replicaOwner(t) // no foreign keys: the rows are the statistics, not the graph
	seedtest.HomePeople(ctx, t, owner, tid)
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one member
	tail := pgtest.Tail{Seed: "htx", From: 1, To: 5000, Each: 1, Like: tid}
	// the rows, their pages, their B-tree heights and their statistics go back with the test
	sharedPG.Analyze(t, "identity.persons")
	pgtest.SeedTail(t, owner, tail, "identity.tenant_memberships") // and analysed
	// autovacuum marks a real table's pages all-visible, which is what prices an index-only scan
	_, err := owner.Exec(ctx, `VACUUM identity.tenant_memberships`)
	require.NoError(t, err)
	memberIDs := make([]string, 0, 5)
	for g := 1; g <= 5; g++ {
		memberIDs = append(memberIDs, uuid.UUID(md5.Sum(fmt.Appendf(nil, "hm0-%d", g))).String()) // md5(text)::uuid
	}
	return memberIDs
}

// The Home statements as the application runs them, under RLS, planned custom and generic on a
// realistic company (review RG1-I4): each is served by its own index exactly, no `enable_*` switch
// is set, and a sequential scan fails. The names are key probes of the asked members (every read of
// the memberships is a probe of a unique key on the membership id, whichever one: APR-M7) and
// primary-key probes of their persons (persons_pkey); the active count reads the company's own
// members through idx_memberships_tenant_active_joined (bounded by the company, never another
// company's), which holds no leaver.
func TestHomeFacts_Statements_UseTheirOwnIndex(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tid := ids.NewV7().String()
	members := seedRealisticPeople(t, tid)
	memberKeys := pgtest.UniqueKeysWith(t, pool, "identity.tenant_memberships", "id")

	named := map[string]any{"tenant_id": tid, "ids": members}
	for name, want := range map[string]struct {
		indexes      []string
		memberProbes bool
	}{
		"HomeMemberNames":   {indexes: []string{"persons_pkey"}, memberProbes: true},
		"HomeActiveMembers": {indexes: []string{"idx_memberships_tenant_active_joined"}},
	} {
		st := pgtest.ShippedStatement(t, "sql/identity_home_figures.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(t, nil, named)...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(t, nil, named)...) },
		} {
			tx, berr := pool.Begin(t.Context())
			require.NoError(t, berr)
			rlstest.SetSessionTenant(t, t.Context(), tx, tenancy.ID(tid))
			got, perr := plan(tx)
			require.NoError(t, tx.Rollback(t.Context()))
			require.NoError(t, perr)
			for _, index := range want.indexes {
				require.Contains(t, got, `"Index Name": "`+index+`"`, "%s (%s) does not use %s:\n%s", name, mode, index, got)
			}
			if want.memberProbes {
				memberKeys.RequireProbes(t, got, name+" ("+mode+")")
			}
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}
