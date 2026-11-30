package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ADR 0077: a deactivation made by platform staff stamps every task move with the operator and no
// member, never with the leaver; a plan with neither moves nothing and ends in a terminal fallback
// result, never an error that retries for ever (LVR-I4).
func TestMemberHandover_StaffDeactivationStampsTheOperatorNeverTheLeaver(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	h, ev := w.handover(t)
	operator := uuid.NewString()
	cmd := w.hcmd("manager", w.to)
	cmd.Plan.RequestedBy, cmd.Plan.OperatorPersonID = "", operator
	require.NoError(t, h.Handle(t.Context(), cmd))

	for _, id := range w.open {
		require.Equal(t, w.to, w.holdsOf(t, id))
		page, err := w.repo.ListByWorkItem(t.Context(), w.tid, id, pagination.Cursor{}, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.True(t, page.Items[0].BySupport, "the move is stamped as platform staff")
		require.Empty(t, page.Items[0].AssignedBy, "no member is named, the leaver least of all")
		require.Equal(t, cmd.Plan.ID, page.Items[0].BatchID)
	}

	other := newBulkWorld(t, 1)
	h2, ev2 := other.handover(t)
	noActor := other.hcmd("manager", other.to)
	noActor.Plan.RequestedBy = ""
	require.NoError(t, h2.Handle(t.Context(), noActor))
	require.Equal(t, other.leaver, other.holdsOf(t, other.open[0]))
	require.Equal(t, "fallback", ev2.got[0].Chosen)
	require.Equal(t, 1, ev2.got[0].Remaining)
	_ = ev
}
