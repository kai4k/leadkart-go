//go:build integration

// arch-test:parallel-safe — the names test uses fresh tenants and persons on the shared pgtest
//   container (RLS isolation) and asserts no plan; the plan gate is serial (it changes the shared
//   statistics) and so runs before it.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
// arch-test:sql-contract — the Home reads of identity (home_facts.sql), run on real Postgres under RLS.
// arch-test:raw-sql-justified — the plan gate seeds a realistic company in bulk as the schema owner
//   (set-based SQL) and gathers its statistics as the owner does.

package adapters_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestHomeFacts_MembersAndNames(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tn, other := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()

	seed := func(tid tenant.ID, first, last string, active bool) (membership.ID, string) {
		t.Helper()
		base := newPerson(t, "hf-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: last,
			IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tid, membership.ID(""), testNow)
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
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for _, stmt := range []string{
		`SET session_replication_role = replica`, // no foreign keys: the rows are the statistics, not the graph
		`INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
		 SELECT md5('hp' || c.k || '-' || g)::uuid, 'hp' || c.k || '-' || g || '@home.test', 'First' || g, 'Last', now()
		 FROM (SELECT 0 AS k, 3000 AS n UNION ALL SELECT k, 200 FROM generate_series(1, 20) k) c CROSS JOIN LATERAL generate_series(1, c.n) g`,
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		 SELECT md5('hm' || c.k || '-' || g)::uuid, md5('hp' || c.k || '-' || g)::uuid, c.tid,
		        CASE WHEN g % 10 = 0 THEN 'inactive' ELSE 'active' END, now() - (g || ' minutes')::interval
		 FROM (SELECT 0 AS k, 3000 AS n, $1::uuid AS tid UNION ALL SELECT k, 200, md5('ht' || k)::uuid FROM generate_series(1, 20) k) c
		 CROSS JOIN LATERAL generate_series(1, c.n) g`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = append(args, tid)
		}
		_, err = owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one member
	tail := pgtest.Tail{Seed: "htx", From: 1, To: 5000, Each: 1, Like: tid}
	// the rows, their pages, their B-tree heights and their statistics go back with the test
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "identity.tenant_memberships", Where: `id IN (SELECT md5('hm' || c.k || '-' || g)::uuid FROM
			(SELECT 0 AS k, 3000 AS n UNION ALL SELECT k, 200 FROM generate_series(1, 20) k) c CROSS JOIN LATERAL generate_series(1, c.n) g)`},
		pgtest.Rows{Table: "identity.persons", Where: "email LIKE 'hp%@home.test'"},
		tail.Rows("identity.tenant_memberships"))
	_, err = owner.Exec(ctx, "ANALYZE identity.persons")
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "identity.tenant_memberships") // and analysed
	memberIDs := make([]string, 0, 5)
	for g := 1; g <= 5; g++ {
		var id string
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('hm0-' || $1::int)::uuid::text`, g).Scan(&id))
		memberIDs = append(memberIDs, id)
	}
	return memberIDs
}

// The Home statements as the application runs them, under RLS, planned custom and generic on a
// realistic company (review RG1-I4): each is served by its own index exactly, no `enable_*` switch
// is set, and a sequential scan fails. The names are key probes of the asked members (every read of
// the memberships is a probe of a unique key on the membership id, whichever one: APR-M7) and
// primary-key probes of their persons (persons_pkey); the active count reads the company's own
// members through idx_memberships_tenant (bounded by the company, never another company's) and
// leaves the leavers out.
func TestHomeFacts_Statements_UseTheirOwnIndex(t *testing.T) {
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
		"HomeActiveMembers": {indexes: []string{"idx_memberships_tenant"}},
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(t, nil, named)...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(t, nil, named)...) },
		} {
			tx, berr := pool.Begin(t.Context())
			require.NoError(t, berr)
			rlstest.SetSessionTenant(t, t.Context(), tx, tid)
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
