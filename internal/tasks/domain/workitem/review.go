package workitem

import (
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
)

// Review refusals. Each is its own sentinel so the HTTP layer can name it.
var (
	ErrReviewRequired    = errs.New(errs.KindConflict, "work_item", "this task is completed by its review")
	ErrReviewNotRequired = errs.New(errs.KindConflict, "work_item", "this task needs no review")
	ErrNotInReview       = errs.New(errs.KindConflict, "work_item", "the task is not in review")
	ErrNotAssignee       = errs.New(errs.KindPermissionDenied, "work_item", "only the assignee submits a task")
	ErrNotReviewer       = errs.New(errs.KindPermissionDenied, "work_item", "not the reviewer of this task")
	ErrSelfDecision      = errs.New(errs.KindPermissionDenied, "work_item", "nobody reviews their own work")
	ErrReviewerRequired  = errs.New(errs.KindInvalidInput, "work_item", "a reviewer is required")
	ErrInvalidRemind     = errs.New(errs.KindInvalidInput, "work_item", "remind_before_minutes must be 0, 15, 60 or 1440")
	ErrRemindNotAllowed  = errs.New(errs.KindInvalidInput, "work_item", "a reminder is for manual or custom tasks of no lead")
)

const reviewCommentMax = 1000

// Decision is what one entry of the review history records.
type Decision string

// The review history's entries.
const (
	DecisionSubmitted Decision = "submitted"
	DecisionApproved  Decision = "approved"
	DecisionReturned  Decision = "returned"
)

// Review is one entry of a task's review history.
type Review struct {
	Decision Decision
	ActorID  string
	Comment  string
	At       time.Time
}

// ReviewRequired reports whether the task completes through a review.
func (w *WorkItem) ReviewRequired() bool { return w.reviewRequired }

// ReviewerID returns the reviewing membership, "" when no review is required.
func (w *WorkItem) ReviewerID() string { return w.reviewerID }

// Reviews returns the review history, oldest first.
func (w *WorkItem) Reviews() []Review { return w.reviews }

// Submit sends the work to its reviewer. Submitting a task already in review is a no-op.
func (w *WorkItem) Submit(actorID, note string, now time.Time) error {
	note, err := w.reviewInput(actorID, note, now)
	if err != nil {
		return err
	}
	if !w.reviewRequired {
		return ErrReviewNotRequired
	}
	if actorID != w.assignedToMembershipID {
		return ErrNotAssignee
	}
	if w.state == StateInReview {
		return nil
	}
	if w.state.IsTerminal() {
		return fmt.Errorf("%w: cannot submit a %s task", ErrConflict, w.state)
	}
	w.state = StateInReview
	w.addReview(DecisionSubmitted, actorID, note, now)
	w.recordEvent(SubmittedEvent{
		WorkItemID: w.id, TenantID: w.tenantID,
		AssignedToMembershipID: w.assignedToMembershipID, ReviewerMembershipID: w.reviewerID, At: now.UTC(),
	})
	return nil
}

// Approve completes work in review. Who may approve is the caller's rule, except that the assignee never may.
func (w *WorkItem) Approve(actorID, comment string, now time.Time) error {
	comment, err := w.reviewInput(actorID, comment, now)
	if err != nil {
		return err
	}
	if err := w.decidable(actorID); err != nil {
		return err
	}
	w.state = StateCompleted
	w.completedAt = now.UTC()
	w.addReview(DecisionApproved, actorID, comment, now)
	w.recordEvent(CompletedEvent{
		WorkItemID: w.id, TenantID: w.tenantID, ActorID: actorID,
		CreditedMembershipID: w.assignedToMembershipID, ReviewedByMembershipID: actorID, At: now.UTC(),
	})
	return nil
}

// Return sends work in review back to in_progress with the reason.
func (w *WorkItem) Return(actorID, comment string, now time.Time) error {
	comment, err := w.reviewInput(actorID, comment, now)
	if err != nil {
		return err
	}
	if comment == "" {
		return fmt.Errorf("%w: a comment is required to return work", ErrInvalid)
	}
	if err := w.decidable(actorID); err != nil {
		return err
	}
	w.state = StateInProgress
	w.addReview(DecisionReturned, actorID, comment, now)
	w.recordEvent(ReturnedEvent{
		WorkItemID: w.id, TenantID: w.tenantID, AssignedToMembershipID: w.assignedToMembershipID,
		ReviewedByMembershipID: actorID, Comment: comment, At: now.UTC(),
	})
	return nil
}

func (w *WorkItem) decidable(actorID string) error {
	if w.state != StateInReview {
		return ErrNotInReview
	}
	if actorID == w.assignedToMembershipID || actorID == w.submitter() {
		return ErrSelfDecision
	}
	return nil
}

func (w *WorkItem) reviewInput(actorID, comment string, now time.Time) (string, error) {
	if err := validateUUIDString("actor id", actorID); err != nil {
		return "", err
	}
	if now.IsZero() {
		return "", fmt.Errorf("%w: now required", ErrInvalid)
	}
	comment = strings.TrimSpace(comment)
	if len(comment) > reviewCommentMax {
		return "", fmt.Errorf("%w: comment length %d > %d", ErrInvalid, len(comment), reviewCommentMax)
	}
	return comment, nil
}

func (w *WorkItem) addReview(d Decision, actorID, comment string, now time.Time) {
	w.reviews = append(w.reviews, Review{Decision: d, ActorID: actorID, Comment: comment, At: now.UTC()})
}

// submitter is who last submitted the work, so a reassignment never lets them decide it.
func (w *WorkItem) submitter() string {
	for i := len(w.reviews) - 1; i >= 0; i-- {
		if w.reviews[i].Decision == DecisionSubmitted {
			return w.reviews[i].ActorID
		}
	}
	return ""
}
