//go:build integration

// SQL-CONTRACT COVERAGE (plan 2026-12-07, Plan 2 fix round 1, I1): the bulk import's reads cost a
// fixed number of statements whatever the chunk holds. ListByEmails hydrates every found member's
// roles and overrides with one statement each (never one per member), and the depth of every
// existing manager is one recursive statement.
// arch-test:no-timeout-needed — a handful of statements per test on t.Context().
//
// SQL-CONTRACT COVERAGE (plan 2026-12-07, Plan 2 fix round 1, I1): the bulk import's reads cost a
// fixed number of statements whatever the chunk holds. ListByEmails hydrates every found member's
// roles and overrides with one statement each (never one per member), and the depth of every
// existing manager is one recursive statement.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// tracedRig is an import rig on a pool of the test's own whose statements are counted.
func tracedRig(t *testing.T) (importRig, *pgtest.QueryCounter) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	counter := pgtest.NewQueryCounter()
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return newImportRig(t, pool), counter
}

// TestImportReads shares one database between its cases, which run one at a time and seed what they read.
func TestImportReads(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                                    // holds the database from the first case to the last
	t.Run("ListByEmailsHydratesInTwoStatements", func(t *testing.T) { // arch-test:serial shares the parent's database
		r, counter := tracedRig(t)
		role2 := r.seedRole(t, r.tn, "Second Read Role")
		ps := awaiting(t, 60)
		ms := imported(t, r.tn, ids.NewV7().String(), ps, []role.ID{r.role, role2}, func(int) int { return -1 })
		require.NoError(t, r.writeChunk(t, ps, ms, nil))
		ctx := ctxOf(t, r.tn)
		read := permission.FromConstant(permission.IdentityPermissions.Users.View)
		require.NoError(t, r.members.UpdateByID(ctx, r.tn, ms[7].ID(), func(m *membership.Membership) (bool, error) {
			return true, m.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), testNow.Add(48*time.Hour), testNow)
		}))
		require.NoError(t, r.members.UpdateByID(ctx, r.tn, ms[9].ID(), func(m *membership.Membership) (bool, error) {
			return true, m.RevokePermission(read, testNow)
		}))
		addrs := make([]email.Address, 0, len(ps))
		for _, p := range ps {
			addrs = append(addrs, p.Email())
		}

		counter.Reset()
		var found []membership.MemberByEmail
		require.NoError(t, r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			var err error
			found, err = r.members.ListByEmails(ctx, r.tn, addrs)
			return err
		}))
		require.Len(t, found, 60)
		require.Equal(t, map[string]int{"ListMembershipsByEmailsInTenant": 1, "ListRoleAssignmentsByMemberships": 1, "ListPermissionOverridesByMemberships": 1},
			withoutTxStatements(counter.Counts()))

		byID := map[memberid.ID]*membership.Membership{}
		for _, f := range found {
			byID[f.Membership.ID()] = f.Membership
			require.ElementsMatch(t, []role.ID{r.role, role2}, f.Membership.RoleAssignments())
		}
		require.Len(t, byID[ms[7].ID()].GrantedPermissions(), 1)
		require.Len(t, byID[ms[9].ID()].RevokedPermissions(), 1)
		require.Empty(t, byID[ms[8].ID()].GrantedPermissions())
	})
	t.Run("DepthsOfManyManagersInOneStatement", func(t *testing.T) { // arch-test:serial shares the parent's database
		r, counter := tracedRig(t)
		// two chains of 5 (depths 0..4) and one member reporting to nobody
		ps := awaiting(t, 11)
		ms := imported(t, r.tn, ids.NewV7().String(), ps, []role.ID{r.role}, func(i int) int {
			switch i {
			case 0, 5, 10:
				return -1
			default:
				return i - 1
			}
		})
		require.NoError(t, r.writeChunk(t, ps, ms, nil))
		asked := []memberid.ID{ms[4].ID(), ms[2].ID(), ms[9].ID(), ms[5].ID(), ms[10].ID()}

		counter.Reset()
		got, err := r.members.GetDepths(ctxOf(t, r.tn), r.tn, asked)
		require.NoError(t, err)
		require.Equal(t, map[memberid.ID]int{ms[4].ID(): 4, ms[2].ID(): 2, ms[9].ID(): 4, ms[5].ID(): 0, ms[10].ID(): 0}, got)
		require.Equal(t, 1, withoutTxStatements(counter.Counts())["GetMembershipDepths"])
		require.Len(t, withoutTxStatements(counter.Counts()), 1)
	})
	// The deepest chain the guard trigger stores answers the cap; a loop written by raw SQL (the
	// trigger bypassed) answers the cap plus one, and the caller refuses any depth at or over the cap.
	t.Run("DepthIsCappedPastTheLimit", func(t *testing.T) { // arch-test:serial shares the parent's database
		r, _ := tracedRig(t)
		n := hierarchy.MaxReportingDepth + 1
		ps := awaiting(t, n+3)
		ms := imported(t, r.tn, ids.NewV7().String(), ps, []role.ID{r.role}, func(i int) int {
			if i == 0 || i == n {
				return -1
			}
			return i - 1
		})
		require.NoError(t, r.writeChunk(t, ps, ms, nil))
		loop := ms[n:]
		seedtest.ReportsTo(t.Context(), t, replicaOwner(t), loop[0].ID().String(), loop[2].ID().String())

		got, err := r.members.GetDepths(ctxOf(t, r.tn), r.tn, []memberid.ID{ms[n-1].ID(), ms[n-2].ID(), loop[1].ID(), memberid.ID(ids.NewV7().String())})
		require.NoError(t, err)
		require.Equal(t, map[memberid.ID]int{
			ms[n-1].ID(): hierarchy.MaxReportingDepth, ms[n-2].ID(): hierarchy.MaxReportingDepth - 1,
			loop[1].ID(): hierarchy.MaxReportingDepth + 1,
		}, got, "chain of %d, loop of 3, one unknown id", n)
	})
}

// withoutTxStatements drops the transaction plumbing (BEGIN, set_config, COMMIT: the statements
// with no sqlc name) from the counts.
func withoutTxStatements(counts map[string]int) map[string]int {
	delete(counts, "")
	return counts
}
