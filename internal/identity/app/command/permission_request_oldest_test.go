package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// Review FG-I1: the Home's approvals widget reads a bounded, constant number of rows however long
// the queue is. One window of the oldest pending requests, the count a floor when more wait.
func TestOldestDecidable_CostsTheSameForAShortAndALongQueue(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	perms := []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign}
	var lastLimit int
	run := func(requesters int) (res query.OldestDecidablePermissionRequestsResult, first *permissionrequest.Request, txs int, n tallyCounts) {
		w := newPRWorld(t)
		c := w.cast(t)
		n = tallyCounts{}
		h := query.NewOldestDecidablePermissionRequestsHandler(txCounter{n: &txs}, w.reqs, command.NewAuthorityReads(tallyMembers{Repository: w.members, n: n}, tallyRoles{Repository: w.roles, n: n}, tallyPersons{Repository: anyPersons{}, n: n}), awClock)
		for range requesters {
			m := w.member(t, w.exec)
			for _, perm := range perms {
				r := w.pending(t, m, perm, 0)
				if first == nil {
					first = r
				}
			}
		}
		admin := actorAs(t, c.admin.ID(), authority.RankAdmin)
		res, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: admin, Rows: 5})
		require.NoError(t, err)
		lastLimit = w.reqs.LastOldestLimit()
		return res, first, txs, n
	}
	short, firstShort, txsShort, nShort := run(3) // 9 waiting
	long, firstLong, txsLong, nLong := run(90)    // 270 waiting
	require.EqualValues(t, 9, short.Count)
	require.False(t, short.Capped, "everything waiting was read: the count is exact")
	require.Equal(t, 5, lastLimit, "only the rows the widget shows are read, never the 100 the count spans: the store keeps only decidable ones, so no slack is needed")
	require.EqualValues(t, 100, long.Count, "the count is its own bounded count, capped at 100")
	require.True(t, long.Capped, "more wait than the window: the count is a floor")
	require.Len(t, short.Oldest, 5)
	require.Len(t, long.Oldest, 5)
	require.Equal(t, firstShort.ID().String(), short.Oldest[0].ID, "the longest-waiting comes first")
	require.Equal(t, firstLong.ID().String(), long.Oldest[0].ID)
	require.Equal(t, 1, txsShort)
	require.Equal(t, 1, txsLong, "one read transaction, not one per window")
	require.Zero(t, nShort["members.GetByIDs"]+nLong["members.GetByIDs"], "no requester is projected: the store applies the rule the rows and the count share")
	require.Equal(t, nShort, nLong, "the same reads (the caller's own fresh facts) for a short and a long queue")
}

// Review FA-I4: the count is the set the caller may decide, by the rows' own rule. The oldest
// twelve requests wait for members an Administrator does not outrank (the owner, another
// Administrator); two the Administrator may decide wait behind them (a manager's, and one of a
// member who left, which the policy still lets them deny). The card says 2 over those 2 rows, the
// same requests the approver queue lists, never "14 for you" over an empty list.
func TestOldestDecidable_CountsOnlyWhatTheCallerMayDecide(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	h := query.NewOldestDecidablePermissionRequestsHandler(fakeUoW{}, w.reqs, command.NewAuthorityReads(w.members, w.roles, anyPersons{}), awClock)
	owner, peer := w.member(t, w.owner), w.member(t, w.admin)
	for _, perm := range []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign, p.Tasks.WorkItems.Reassign, p.Users.View, p.Roles.View} {
		w.pending(t, owner, perm, 0)
		w.pending(t, peer, perm, 0)
	}
	mgrs := w.pending(t, c.mgr, p.Crm.Leads.ReadAll, 0)
	left := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.exec}), Status: membership.StatusLeft, LeftAt: testNow})
	leftReq := w.pending(t, left, p.Crm.Leads.Read, 0)
	w.pending(t, c.admin, p.Crm.Leads.Assign, 0) // the caller's own: never theirs to decide

	admin := actorAs(t, c.admin.ID(), authority.RankAdmin)
	res, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: admin, Rows: 5})
	require.NoError(t, err)
	require.EqualValues(t, 2, res.Count, "only what the Administrator may decide: no request of a member they do not outrank, never their own")
	require.False(t, res.Capped)
	var got []permissionrequest.ID
	for _, r := range res.Oldest {
		got = append(got, permissionrequest.ID(r.ID))
	}
	require.Equal(t, []permissionrequest.ID{mgrs.ID(), leftReq.ID()}, got, "the rows are the counted set, oldest first")
	var queued []permissionrequest.ID
	for _, it := range w.queueAs(t, admin).Page.Items {
		queued = append(queued, it.Request.ID())
	}
	require.ElementsMatch(t, queued, got, "the same requests the approver queue lists")
}

// The same authority rules as the queue: nothing for a caller who decides nothing, and only the
// reports of a manager below the Admin tier.
func TestOldestDecidable_FollowsTheQueuesRules(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	var txs int
	n := tallyCounts{}
	h := query.NewOldestDecidablePermissionRequestsHandler(txCounter{n: &txs}, w.reqs, command.NewAuthorityReads(tallyMembers{Repository: w.members, n: n}, tallyRoles{Repository: w.roles, n: n}, tallyPersons{Repository: anyPersons{}, n: n}), awClock)
	mine := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	for range 4 {
		w.pending(t, w.member(t, w.exec), p.Crm.Leads.Read, 0)
	}
	exec := actorAs(t, c.other.ID(), authority.RankUser, p.Crm.Leads.Read)
	res, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: exec, Rows: 5})
	require.NoError(t, err)
	require.Zero(t, res.Count)
	require.Empty(t, res.Oldest)
	require.Zero(t, txs+len(n), "a caller who can decide nothing costs no read")

	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	res, err = h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: tl, Rows: 5})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Count)
	require.Len(t, res.Oldest, 1)
	require.Equal(t, mine.ID().String(), res.Oldest[0].ID)

	_, err = h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Rows: 5})
	require.ErrorIs(t, err, authority.ErrNoAuthority, "the zero actor is refused")
}
