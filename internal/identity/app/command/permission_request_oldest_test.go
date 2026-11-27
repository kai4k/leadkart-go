package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

// Review FG-I1: the Home's approvals widget reads a bounded, constant number of rows however long
// the queue is. One window of the oldest pending requests, the count a floor when more wait.
func TestOldestDecidable_CostsTheSameForAShortAndALongQueue(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	perms := []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign}
	var lastLimit int
	run := func(requesters int) (res command.OldestDecidablePermissionRequestsResult, first *permissionrequest.Request, txs int, n tallyCounts) {
		w := newPRWorld(t)
		c := w.cast(t)
		n = tallyCounts{}
		h := command.NewOldestDecidablePermissionRequestsHandler(txCounter{n: &txs}, w.reqs, tallyMembers{Repository: w.members, n: n}, tallyRoles{Repository: w.roles, n: n}, tallyPersons{Repository: anyPersons{}, n: n}, awClock)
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
		res, err := h.Handle(t.Context(), command.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: admin, Rows: 5})
		require.NoError(t, err)
		lastLimit = w.reqs.LastOldestLimit()
		return res, first, txs, n
	}
	short, firstShort, txsShort, nShort := run(3) // 9 waiting
	long, firstLong, txsLong, nLong := run(90)    // 270 waiting
	require.EqualValues(t, 9, short.Count)
	require.False(t, short.Capped, "everything waiting was read: the count is exact")
	require.LessOrEqual(t, lastLimit, 10, "only the rows the widget shows (plus a little slack for undecidable ones) are read and projected, never the 100 the count spans")
	require.EqualValues(t, 100, long.Count, "the count is its own bounded count, capped at 100")
	require.True(t, long.Capped, "more wait than the window: the count is a floor")
	require.Len(t, short.Oldest, 5)
	require.Len(t, long.Oldest, 5)
	require.Equal(t, firstShort.ID(), short.Oldest[0].ID(), "the longest-waiting comes first")
	require.Equal(t, firstLong.ID(), long.Oldest[0].ID())
	require.Equal(t, 1, txsShort)
	require.Equal(t, 1, txsLong, "one read transaction, not one per window")
	require.Equal(t, 1, nLong["members.GetByIDs"], "one batch for all requesters of the window")
	require.Equal(t, nShort["members.GetByID"], nLong["members.GetByID"])
	require.Equal(t, nShort["persons.GetByIDs"], nLong["persons.GetByIDs"])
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
	h := command.NewOldestDecidablePermissionRequestsHandler(txCounter{n: &txs}, w.reqs, tallyMembers{Repository: w.members, n: n}, tallyRoles{Repository: w.roles, n: n}, tallyPersons{Repository: anyPersons{}, n: n}, awClock)
	mine := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	for range 4 {
		w.pending(t, w.member(t, w.exec), p.Crm.Leads.Read, 0)
	}
	exec := actorAs(t, c.other.ID(), authority.RankUser, p.Crm.Leads.Read)
	res, err := h.Handle(t.Context(), command.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: exec, Rows: 5})
	require.NoError(t, err)
	require.Zero(t, res.Count)
	require.Empty(t, res.Oldest)
	require.Zero(t, txs+len(n), "a caller who can decide nothing costs no read")

	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	res, err = h.Handle(t.Context(), command.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: tl, Rows: 5})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Count)
	require.Len(t, res.Oldest, 1)
	require.Equal(t, mine.ID(), res.Oldest[0].ID())

	_, err = h.Handle(t.Context(), command.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Rows: 5})
	require.ErrorIs(t, err, authority.ErrNoAuthority, "the zero actor is refused")
}
