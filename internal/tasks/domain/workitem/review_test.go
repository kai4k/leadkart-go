package workitem_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// reviewed builds a task with a reviewer and a 15 minute reminder.
func reviewed(t *testing.T) (w *workitem.WorkItem, assignee, reviewer string) {
	t.Helper()
	p := sampleParams(t, fixedNow)
	p.ReviewRequired, p.ReviewerID, p.RemindBeforeMinutes = true, newID(t), 15
	w, err := workitem.NewManual(p)
	require.NoError(t, err)
	w.PullEvents()
	return w, p.AssignedToMembershipID, p.ReviewerID
}

func TestWorkItem_CompleteRefusedWhenReviewRequired(t *testing.T) {
	t.Parallel()
	w, assignee, _ := reviewed(t)
	require.ErrorIs(t, w.Complete(assignee, fixedNow), workitem.ErrReviewRequired)
}

func TestWorkItem_ReturnNeedsACommentAndNobodyDecidesTheirOwnWork(t *testing.T) {
	t.Parallel()
	w, assignee, reviewer := reviewed(t)
	require.ErrorIs(t, w.Approve(reviewer, "", fixedNow), workitem.ErrNotInReview)
	require.NoError(t, w.Submit(assignee, "", fixedNow))
	require.ErrorIs(t, w.Return(reviewer, " ", fixedNow), workitem.ErrInvalid)
	require.ErrorIs(t, w.Approve(assignee, "", fixedNow), workitem.ErrSelfDecision)
	require.NoError(t, w.Return(reviewer, "add the batch number", fixedNow))
	require.Equal(t, workitem.StateInProgress, w.State())
}

func TestWorkItem_InReviewIsNeverOverdueNorReminded(t *testing.T) {
	t.Parallel()
	w, assignee, _ := reviewed(t)
	require.NoError(t, w.Submit(assignee, "", fixedNow))
	w.PullEvents()
	require.NoError(t, w.MarkOverdue(fixedNow.Add(24*time.Hour)))
	require.NoError(t, w.MarkReminded(fixedNow))
	require.Equal(t, workitem.StateInReview, w.State())
	require.Zero(t, w.RemindedAt())
	require.Empty(t, w.PullEvents())
}

func TestApprove_CompletedEventCreditsTheAssignee(t *testing.T) {
	t.Parallel()
	w, assignee, reviewer := reviewed(t)
	require.NoError(t, w.Submit(assignee, "", fixedNow))
	w.PullEvents()
	require.NoError(t, w.Approve(reviewer, "", fixedNow))
	events := w.PullEvents()
	require.Len(t, events, 1)
	done, ok := events[0].(workitem.CompletedEvent)
	require.True(t, ok)
	require.Equal(t, assignee, done.CreditedMembershipID)
	require.Equal(t, reviewer, done.ReviewedByMembershipID)
}

func TestWorkItem_RemindsOnce(t *testing.T) {
	t.Parallel()
	w, _, _ := reviewed(t)
	require.NoError(t, w.MarkReminded(fixedNow))
	require.NoError(t, w.MarkReminded(fixedNow.Add(time.Minute)))
	require.Len(t, w.PullEvents(), 1)
}

func TestValidateReminder_RefusesLeadWorkAndOtherTypes(t *testing.T) {
	t.Parallel()
	require.NoError(t, workitem.ValidateReminder(0, workitem.TypeFollowUp, "lead"))
	require.NoError(t, workitem.ValidateReminder(60, workitem.TypeCustom, ""))
	require.ErrorIs(t, workitem.ValidateReminder(30, workitem.TypeManual, ""), workitem.ErrInvalidRemind)
	require.ErrorIs(t, workitem.ValidateReminder(15, workitem.TypeManual, newID(t)), workitem.ErrRemindNotAllowed)
	require.ErrorIs(t, workitem.ValidateReminder(15, workitem.TypeFollowUp, ""), workitem.ErrRemindNotAllowed)
}

func TestWorkItem_ASubmitterNeverDecidesTheirOwnSubmission(t *testing.T) {
	t.Parallel()
	w, assignee, reviewer := reviewed(t)
	require.NoError(t, w.Submit(assignee, "", fixedNow))
	require.NoError(t, w.Reassign(newID(t), reviewer, "cover", fixedNow))
	require.Equal(t, workitem.StateInProgress, w.State())

	// a row left in review by a reassignment made before that rule
	legacy := workitem.UnmarshalFromDB(workitem.Snapshot{
		State: workitem.StateInReview, AssignedToMembershipID: newID(t),
		Reviews: []workitem.Review{{Decision: workitem.DecisionSubmitted, ActorID: assignee}},
	})
	require.ErrorIs(t, legacy.Approve(assignee, "", fixedNow), workitem.ErrSelfDecision)
}
