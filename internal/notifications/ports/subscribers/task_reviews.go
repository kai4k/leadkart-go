package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// arch-test:idempotency-via-dedup-window — every handler routes through CreateNotification → repository.Add,
// whose dedup probe (recipient, source, category) suppresses a re-delivered event. The source id carries the
// event time, so a second submission or return of the same task is a new notice.

// Handler names for the task review notices — CI-stable. DO NOT rename.
const (
	HandlerWorkItemSubmitted = "notifications.subscribers.WorkItemSubmitted"
	HandlerWorkItemReturned  = "notifications.subscribers.WorkItemReturned"
	HandlerWorkItemDueSoon   = "notifications.subscribers.WorkItemDueSoon"
)

// TaskReviewSubscriber tells a reviewer a task waits for them, and an assignee it came back or is due soon.
type TaskReviewSubscriber struct {
	create command.CreateNotificationHandler
}

// NewTaskReviewSubscriber wires the subscriber.
func NewTaskReviewSubscriber(create command.CreateNotificationHandler) *TaskReviewSubscriber {
	return &TaskReviewSubscriber{create: create}
}

// TaskReviewHandlers registers the three notices. Due soon is a claim about now, so it is not replayed.
func TaskReviewHandlers(s *TaskReviewSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerWorkItemSubmitted, s.HandleSubmitted)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerWorkItemReturned, s.HandleReturned)),
		cqrs.NewEventHandler(HandlerWorkItemDueSoon, s.HandleDueSoon),
	}
}

// HandleSubmitted tells the reviewer.
func (s *TaskReviewSubscriber) HandleSubmitted(ctx context.Context, e *tasksevents.WorkItemSubmittedV1) error {
	return s.tell(ctx, command.CreateNotificationCommand{
		TenantID:              tenancy.ID(e.TenantIDClaim.String()),
		RecipientMembershipID: memberid.ID(e.ReviewerMembershipID.String()),
		CreatedByMembershipID: memberid.ID(e.AssignedToMembershipID.String()),
		Category:              notification.CategoryWorkItemReview, Title: "Task to review", Body: "A task was submitted for your review.",
		SourceEntityID: fmt.Sprintf("%s:%d", e.WorkItemID, e.OccurredAtUTC.Unix()),
	})
}

// HandleReturned tells the assignee, with the reviewer's comment.
func (s *TaskReviewSubscriber) HandleReturned(ctx context.Context, e *tasksevents.WorkItemReturnedV1) error {
	return s.tell(ctx, command.CreateNotificationCommand{
		TenantID:              tenancy.ID(e.TenantIDClaim.String()),
		RecipientMembershipID: memberid.ID(e.AssignedToMembershipID.String()),
		CreatedByMembershipID: memberid.ID(e.ReviewedByMembershipID.String()),
		Category:              notification.CategoryWorkItemReturned, Title: "Task returned", Body: e.Comment,
		SourceEntityID: fmt.Sprintf("%s:%d", e.WorkItemID, e.OccurredAtUTC.Unix()),
	})
}

// HandleDueSoon reminds the assignee. The source carries the due time, so a moved date reminds again.
func (s *TaskReviewSubscriber) HandleDueSoon(ctx context.Context, e *tasksevents.WorkItemDueSoonV1) error {
	return s.tell(ctx, command.CreateNotificationCommand{
		TenantID:              tenancy.ID(e.TenantIDClaim.String()),
		RecipientMembershipID: memberid.ID(e.AssignedToMembershipID.String()),
		Category:              notification.CategoryWorkItemDueSoon, Title: "Task due soon", Body: "Open it to see when it is due.",
		SourceEntityID: fmt.Sprintf("%s:%d", e.WorkItemID, e.DueAtUTC.Unix()),
	})
}

func (s *TaskReviewSubscriber) tell(ctx context.Context, cmd command.CreateNotificationCommand) error {
	cmd.SourceModule, cmd.SourceEntityType = "tasks", SourceWorkItem
	if _, err := s.create.Handle(ctx, cmd); err != nil {
		return fmt.Errorf("notifications tasks %s: %w", cmd.Category, err)
	}
	return nil
}
