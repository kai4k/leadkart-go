package workitem_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ADR 0077: a task moved by platform staff names the operator and no member, and keeps its assigner
// (staff is nobody of the company, so nobody becomes "the one who assigned it").
func TestReassignInBatchAs_StaffNamesTheOperatorAndKeepsTheAssigner(t *testing.T) {
	t.Parallel()
	w := mustNewManual(t, fixedNow)
	_ = w.PullEvents()
	assigner := w.AssignedByMembershipID()
	operator := newID(t)
	require.NoError(t, w.ReassignInBatchAs(newID(t), "", operator, "Left the company", newID(t), fixedNow))
	ev, ok := w.PullEvents()[0].(workitem.ReassignedEvent)
	require.True(t, ok)
	require.Empty(t, ev.ReassignedByMembershipID)
	require.Equal(t, operator, ev.ActOperatorID)
	require.Equal(t, assigner, w.AssignedByMembershipID())

	require.ErrorIs(t, w.ReassignInBatchAs(newID(t), "", "", "", "", fixedNow), workitem.ErrInvalid)
	require.ErrorIs(t, w.ReassignInBatchAs(newID(t), newID(t), newID(t), "", "", fixedNow), workitem.ErrInvalid)
}
