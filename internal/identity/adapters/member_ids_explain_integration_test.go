//go:build integration

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The reads of a list of members (lane ST): over a 5,000-member company, each member holding a role, a
// permission override and a login, beside a long tail of 5,000 small companies, every statement that takes
// a list of member ids reads each listed member by a probe of a unique key that fixes the id (and each
// joined row by its own key), under the custom and the generic plan, never the company's members, roles
// or assignments as a set, and never a sequential scan. A generic plan prices "tenant_id = $1" at
// 1 / n_distinct(tenant_id), about one row beside the tail, so a company-led index looks as cheap as a key.
func TestMemberIDReads_ProbeEachMemberBesideATail(t *testing.T) {
	w := newTreeWorld(t)
	root := w.seedBigTree(t, 5000)
	tid := w.owner.TenantID
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	mine := pgtest.Rows{Where: "tenant_id = $1::uuid", Args: []any{tid}}
	tail := pgtest.Tail{Seed: "mi-tail", From: 1, To: 5000, Each: 1, Like: tid}
	tailed := []string{"identity.tenant_memberships", "identity.roles", "identity.role_assignments", "identity.membership_permission_overrides"}
	giveBack := []pgtest.Rows{
		{Table: "identity.membership_logins", Where: "membership_id IN (SELECT id FROM identity.tenant_memberships WHERE tenant_id = $1::uuid)", Args: []any{tid}},
		{Table: "identity.membership_permission_overrides", Where: mine.Where, Args: mine.Args},
		{Table: "identity.role_assignments", Where: mine.Where, Args: mine.Args},
	}
	for _, table := range tailed {
		giveBack = append(giveBack, tail.Rows(table))
	}
	sharedPG.GiveBack(t, giveBack...)
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// every member holds the company's role (the owner already holds it), an override and a login
		`INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
		 SELECT m.id, (SELECT r.id FROM identity.roles r WHERE r.tenant_id = $1::uuid ORDER BY r.id LIMIT 1), $1::uuid, now()
		 FROM identity.tenant_memberships m WHERE m.tenant_id = $1::uuid
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO identity.membership_permission_overrides (membership_id, permission_name, kind, tenant_id, updated_at)
		 SELECT m.id, 'crm.leads.read', 'granted', $1::uuid, now() FROM identity.tenant_memberships m WHERE m.tenant_id = $1::uuid
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO identity.membership_logins (membership_id, security_stamp, updated_at)
		 SELECT m.id, gen_random_uuid(), now() FROM identity.tenant_memberships m WHERE m.tenant_id = $1::uuid
		 ON CONFLICT DO NOTHING`,
	} {
		var args []any
		if len(stmt) > 0 && stmt[0] != 'S' {
			args = append(args, tid)
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.SeedTail(t, owner, tail, tailed...) // and analysed
	_, err = owner.Exec(ctx, `ANALYZE identity.membership_logins`)
	require.NoError(t, err)

	// a page of 40 members from the middle of the tree
	nodes := w.subtree(t, tid, root)
	ids := make([]string, 0, 40)
	for _, n := range nodes[len(nodes)/2 : len(nodes)/2+40] {
		ids = append(ids, n.ID)
	}
	key := func(table, column string) pgtest.UniqueKeys { return pgtest.UniqueKeysWith(t, w.pool, table, column) }
	members, persons := key("identity.tenant_memberships", "id"), key("identity.persons", "id")
	assignments, roles := key("identity.role_assignments", "membership_id"), key("identity.roles", "id")
	overrides, logins := key("identity.membership_permission_overrides", "membership_id"), key("identity.membership_logins", "membership_id")

	for _, tc := range []struct {
		file, name string
		positional []any
		named      map[string]any
		keys       []pgtest.UniqueKeys
	}{
		{"sql/memberships.sql", "ListMembershipsByIDs", []any{ids}, nil, []pgtest.UniqueKeys{members}},
		{"sql/memberships.sql", "GetMembershipDepths", nil, map[string]any{"tenant_id": tid, "ids": ids, "max_depth": int32(hierarchy.MaxReportingDepth)}, []pgtest.UniqueKeys{members}},
		{"sql/memberships.sql", "ListMemberNames", nil, map[string]any{"tenant_id": tid, "ids": ids}, []pgtest.UniqueKeys{members, persons}},
		{"sql/memberships.sql", "ListRoleAssignmentsByMemberships", nil, map[string]any{"ids": ids}, []pgtest.UniqueKeys{assignments}},
		{"sql/memberships.sql", "ListPermissionOverridesByMemberships", nil, map[string]any{"ids": ids}, []pgtest.UniqueKeys{overrides}},
		{"sql/member_roles.sql", "ListMembersForRanking", nil, map[string]any{"tenant_id": tid, "ids": ids}, []pgtest.UniqueKeys{members, persons}},
		{"sql/member_roles.sql", "ListRolesOfMembers", nil, map[string]any{"tenant_id": tid, "member_ids": ids}, []pgtest.UniqueKeys{assignments, roles}},
		{"sql/logins.sql", "RegisterLoginFailedLogins", nil, map[string]any{
			"now": time.Now(), "max_failed": int32(5), "lock_secs": float64(900), "window_secs": float64(900), "membership_ids": ids[:3], // one person's logins, a handful
		}, []pgtest.UniqueKeys{members}},
	} {
		st := pgtest.ShippedStatement(t, tc.file, tc.name)
		args := st.Args(t, tc.positional, tc.named)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
		} {
			var got string
			err := pg.NewTransactor(w.pool).WithinTxPgxTenant(ctx, tid, func(_ context.Context, tx pgx.Tx) error {
				var perr error
				got, perr = plan(tx)
				return perr
			})
			require.NoError(t, err, "%s (%s)", tc.name, mode)
			what := tc.name + " (" + mode + ")"
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s scans a table:\n%s", what, got)
			for _, k := range tc.keys {
				k.RequireProbes(t, got, what)
			}
			if tc.name == "RegisterLoginFailedLogins" {
				requireLoginProbes(t, got, logins, what)
			}
		}
	}
}

// requireLoginProbes requires the failed-login update to read membership_logins only by probes of its
// key, as [pgtest.UniqueKeys.RequireProbes] does for a read: the UPDATE's ModifyTable node names the
// table it writes, not a read, so RequireProbes cannot be pointed at the statement. Every scan of the
// table (the locking probe of each named login, and the UPDATE's row of each) is an Index Scan of a
// unique key whose condition fixes membership_id; at least the locking probe and the update's row.
func requireLoginProbes(t *testing.T, plan string, logins pgtest.UniqueKeys, what string) {
	t.Helper()
	scans := 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		if n.Relation != "membership_logins" || n.NodeType == "ModifyTable" {
			return
		}
		scans++
		_, isKey := logins.Indexes[n.IndexName]
		require.True(t, n.NodeType == "Index Scan" && isKey && strings.Contains(n.IndexCond, "membership_id = "),
			"%s reads membership_logins by %s %q (%s), not a probe of its key:\n%s", what, n.NodeType, n.IndexName, n.IndexCond, plan)
	})
	require.GreaterOrEqual(t, scans, 2, "%s: the lock and the update each probe the key:\n%s", what, plan)
}
