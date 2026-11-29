package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ADR 0077: a deactivation made by platform staff stamps every task move with the operator and no
// member, never with the leaver; a plan with neither is refused.
func TestMemberHandover_StaffDeactivationStampsTheOperatorNeverTheLeaver(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	h, _ := w.handover(t)
	operator := uuid.NewString()
	cmd := w.hcmd("manager", w.to)
	cmd.RequestedBy, cmd.OperatorPersonID = "", operator
	require.NoError(t, h.Handle(t.Context(), cmd))

	for _, id := range w.open {
		require.Equal(t, w.to, w.holdsOf(t, id))
		page, err := w.repo.ListByWorkItem(t.Context(), w.tid, id, pagination.Cursor{}, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.True(t, page.Items[0].BySupport, "the move is stamped as platform staff")
		require.Empty(t, page.Items[0].AssignedBy, "no member is named, the leaver least of all")
		require.Equal(t, cmd.HandoverID.String(), page.Items[0].BatchID)
	}

	noActor := w.hcmd("manager", w.to)
	noActor.RequestedBy = ""
	require.Error(t, h.Handle(t.Context(), noActor))
}
