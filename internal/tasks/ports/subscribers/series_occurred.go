package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// HandlerSeriesOccurred is the CI-stable handler name for the series subscriber.
const HandlerSeriesOccurred = "tasks.subscribers.SeriesOccurred"

// Idempotent by natural-key-precheck: one work item per (series, date) is unique in the
// database, so a replay is refused as already existing and acked.

// SeriesOccurredSubscriber raises the work item of one occurrence.
type SeriesOccurredSubscriber struct {
	create command.CreateWorkItemHandler
	pause  command.PauseDepartedSeriesHandler
	log    *slog.Logger
}

// NewSeriesOccurredSubscriber wires the subscriber. log is required.
func NewSeriesOccurredSubscriber(create command.CreateWorkItemHandler, pause command.PauseDepartedSeriesHandler, log *slog.Logger) *SeriesOccurredSubscriber {
	if log == nil {
		panic("subscribers: NewSeriesOccurredSubscriber log required")
	}
	return &SeriesOccurredSubscriber{create: create, pause: pause, log: log}
}

// Handle is the typed cqrs handler for `tasks.task_series_occurred.v1`.
func (h *SeriesOccurredSubscriber) Handle(ctx context.Context, evt *integrationevents.TaskSeriesOccurredV1) error {
	date, err := time.Parse(time.DateOnly, evt.OccurrenceDate)
	if err != nil {
		return fmt.Errorf("tasks subscribers: occurrence date: %w", err)
	}
	cmd := command.CreateWorkItemCommand{
		TenantID:               tenancy.ID(evt.TenantIDClaim.String()),
		Type:                   workitem.Type(evt.Type),
		Priority:               workitem.Priority(evt.Priority),
		Title:                  evt.Title,
		Description:            evt.Description,
		AssignedToMembershipID: evt.AssignedToMembershipID.String(),
		AssignedByMembershipID: evt.AssignedByMembershipID.String(),
		DueAt:                  evt.DueAtUTC,
		ReviewRequired:         evt.ReviewRequired,
		SeriesID:               evt.SeriesID.String(),
		OccurrenceDate:         date,
	}
	if evt.ReviewerMembershipID != uuid.Nil {
		cmd.ReviewerMembershipID = evt.ReviewerMembershipID.String()
	}
	_, err = h.create.Handle(ctx, cmd)
	switch {
	case err == nil, errors.Is(err, workitem.ErrAlreadyExistsForSource):
		return nil
	case errors.Is(err, command.ErrInvalidAssignee), errors.Is(err, workitem.ErrReviewerRequired):
		// the assignee or reviewer has left: a retry cannot succeed
		h.log.WarnContext(ctx, "tasks: occurrence skipped, series paused", "err", err,
			"series_id", evt.SeriesID.String(), "tenant_id", evt.TenantIDClaim.String(), "date", evt.OccurrenceDate)
		if err := h.pause.Handle(ctx, command.PauseDepartedSeriesCommand{TenantID: cmd.TenantID, SeriesID: taskseries.ID(cmd.SeriesID),
			AssigneeID: cmd.AssignedToMembershipID, ReviewerID: cmd.ReviewerMembershipID}); err != nil {
			return fmt.Errorf("tasks subscribers: pause series: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("tasks subscribers: raise occurrence: %w", err)
	}
}

// SeriesHandlers is the recurring-task registration.
func SeriesHandlers(s *SeriesOccurredSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{cqrs.NewEventHandler(HandlerSeriesOccurred, s.Handle)}
}
