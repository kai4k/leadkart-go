package command_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

func (w *world) bulkApprove(c approval.Caller, note string, ids ...approval.ID) (command.BulkApproveResult, error) {
	return w.bulkApproveIn(w.t.Context(), c, note, ids...)
}

func (w *world) bulkApproveIn(ctx context.Context, c approval.Caller, note string, ids ...approval.ID) (command.BulkApproveResult, error) {
	decide := command.NewDecideApprovalHandler(fakeUoW{}, w.money, w.approvals, w.team, w.policy, w.orders, w.writeOffs, w.balances, w.numbers, now,
		func() writeoff.ID { return writeoff.ID(uuid.NewString()) })
	return command.NewBulkApproveHandler(decide).Handle(ctx, command.BulkApproveCommand{TenantID: w.tid, RequestIDs: ids, Note: note, Caller: c})
}

func (w *world) pendingDiscount() approval.ID {
	w.t.Helper()
	id, err := w.askDiscount(w.quote(1000))
	require.NoError(w.t, err)
	return id
}

// TestBulkApprove_SkipsDecided: of a selection, the requests already decided are skipped with their
// reason and the rest are approved, each on its own.
func TestBulkApprove_SkipsDecided(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	by := caller(manager, 20, approval.KindDiscount)
	rejected, withdrawn := w.pendingDiscount(), w.pendingDiscount()
	first, second := w.pendingDiscount(), w.pendingDiscount()
	require.NoError(t, w.decide(rejected, by, command.ActionReject, "too low a margin"))
	require.NoError(t, w.decide(withdrawn, caller(rep, 50), command.ActionWithdraw, ""))
	missing := approval.ID(uuid.NewString())

	res, err := w.bulkApprove(by, " quarter-end push ", first, rejected, missing, first, withdrawn, second)
	require.NoError(t, err)

	require.Equal(t, []approval.ID{first, second}, res.Approved, "a repeated id is approved once")
	require.Len(t, res.Skipped, 3)
	for i, want := range []struct {
		id  approval.ID
		err error
	}{{rejected, approval.ErrInvalidTransition}, {missing, approval.ErrNotFound}, {withdrawn, approval.ErrInvalidTransition}} {
		require.Equal(t, want.id, res.Skipped[i].ID)
		require.ErrorIs(t, res.Skipped[i].Reason, want.err)
	}
	r, err := w.approvals.GetByID(t.Context(), w.tid, second)
	require.NoError(t, err)
	require.Equal(t, approval.StateApproved, r.State())
	require.Equal(t, "quarter-end push", r.DecisionReason(), "the note is kept on the approved request")
}

func TestBulkApprove_SkipsWhatTheCallerMayNotDecide(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.pendingDiscount()
	res, err := w.bulkApprove(caller(rep, 50, approval.KindDiscount), "", id)
	require.NoError(t, err)
	require.Empty(t, res.Approved)
	require.Len(t, res.Skipped, 1)
	require.ErrorIs(t, res.Skipped[0].Reason, approval.ErrSelfDecision)
}

// TestBulkApprove_StopsWhenTheCallerIsGone: a cancelled request decides no further item.
func TestBulkApprove_StopsWhenTheCallerIsGone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.pendingDiscount()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := w.bulkApproveIn(ctx, caller(manager, 20, approval.KindDiscount), "", id)
	require.ErrorIs(t, err, context.Canceled)
	r, err := w.approvals.GetByID(t.Context(), w.tid, id)
	require.NoError(t, err)
	require.Equal(t, approval.StatePending, r.State())
}

func TestBulkApprove_ABadNoteApprovesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.pendingDiscount()
	_, err := w.bulkApprove(caller(manager, 20, approval.KindDiscount), strings.Repeat("a", approval.MaxReasonChars+1), id)
	require.ErrorIs(t, err, approval.ErrInvalid)
	r, err := w.approvals.GetByID(t.Context(), w.tid, id)
	require.NoError(t, err)
	require.Equal(t, approval.StatePending, r.State())
}
