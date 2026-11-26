//go:build integration

// arch-test:parallel-safe — fresh tenants and persons on the shared pgtest container, RLS isolation.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
// arch-test:sql-contract — the Home reads of identity (home_facts.sql), run on real Postgres under RLS.

package adapters_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestHomeFacts_ApprovalsMembersAndNames(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants, reqs := adapters.NewTenantRepository(pool, tx), adapters.NewPermissionRequestRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tn, other := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()

	seed := func(tid tenant.ID, first, last string, active bool) (membership.ID, string) {
		t.Helper()
		base := newPerson(t, "hf-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: last,
			PasswordHash: base.PasswordHash(), SecurityStamp: base.SecurityStamp(), IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tid, membership.ID(""), testNow)
		require.NoError(t, err)
		if !active {
			require.NoError(t, m.Deactivate("left", testNow))
		}
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m))
		return m.ID(), p.ID().String()
	}
	asha, ashaPerson := seed(tn, "Asha", "Rao", true)
	bob, _ := seed(tn, "Bob", "Approver", true)
	leaver, _ := seed(tn, "Vikram", "Leaver", false)
	foreign, _ := seed(other, "Eve", "Elsewhere", true)

	file := func(tid tenant.ID, who membership.ID, perm string, at time.Time) *permissionrequest.Request {
		t.Helper()
		r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tid, who, permission.FromConstant(perm), 7, "needed for the quarterly close", at)
		require.NoError(t, err)
		require.NoError(t, reqs.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), r))
		return r
	}
	p := permission.IdentityPermissions
	first := file(tn, asha, p.Crm.Leads.Read, testNow)
	second := file(tn, asha, p.Crm.Leads.ReadAll, testNow.Add(time.Minute))
	file(tn, bob, p.Crm.Leads.Assign, testNow.Add(2*time.Minute)) // Bob's own: he cannot decide it
	cancelled := file(tn, asha, p.Inventory.Stock.Read, testNow.Add(3*time.Minute))
	file(other, foreign, p.Crm.Leads.Read, testNow)
	require.NoError(t, reqs.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), tn, cancelled.ID(), func(r *permissionrequest.Request) (bool, error) {
		return true, r.Cancel(testNow.Add(5 * time.Minute))
	}))

	got, err := facts.PendingApprovals(t.Context(), tenancy.ID(tn.String()), bob.String(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, got.Count, "Bob's own request, the cancelled one and another company's are not his to decide")
	require.Len(t, got.Oldest, 1)
	require.Equal(t, first.ID().String(), got.Oldest[0].ID, "the longest-waiting first")
	require.Equal(t, "Asha Rao", got.Oldest[0].RequesterName)
	require.WithinDuration(t, testNow, got.Oldest[0].CreatedAt, time.Second)
	_ = second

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

func TestHomeFacts_Statements_NeverSeqScan(t *testing.T) {
	pool := repoFixture(t)
	tid := ids.NewV7().String()
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid)
	_, err = conn.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)

	named := map[string]any{"tenant_id": tid, "caller": ids.NewV7().String(), "row_limit": int32(5), "ids": []string{ids.NewV7().String()}}
	for name, index := range map[string]string{
		"HomePendingApprovals": `"Index Name": "idx_permission_requests_tenant_pending"`,
		"HomeMemberNames":      `"Index Name": "`,
		"HomeActiveMembers":    `"Index Name": "idx_memberships_tenant`,
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(nil, named)...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(nil, named)...) },
		} {
			tx, berr := conn.Begin(t.Context())
			require.NoError(t, berr)
			got, perr := plan(tx)
			require.NoError(t, tx.Rollback(t.Context()))
			require.NoError(t, perr)
			require.Contains(t, got, index, "%s (%s):\n%s", name, mode, got)
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}
