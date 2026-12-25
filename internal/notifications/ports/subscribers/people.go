package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	peopleevents "github.com/leadkart/leadkart-go/internal/people/integrationevents"
)

// arch-test:idempotency-via-dedup-window — every handler routes through CreateNotification → repository.Add,
// whose dedup probe (recipient, source, category) suppresses a re-delivered event.

// Handler names for the People notices — CI-stable. DO NOT rename.
const (
	HandlerLeaveRequested          = "notifications.subscribers.LeaveRequested"
	HandlerLeaveApproved           = "notifications.subscribers.LeaveApproved"
	HandlerLeaveRejected           = "notifications.subscribers.LeaveRejected"
	HandlerCorrectionRequested     = "notifications.subscribers.CorrectionRequested"
	HandlerCorrectionApproved      = "notifications.subscribers.CorrectionApproved"
	HandlerCorrectionRejected      = "notifications.subscribers.CorrectionRejected"
	HandlerDailyReportReturned     = "notifications.subscribers.DailyReportReturned"
	HandlerDailyReportDue          = "notifications.subscribers.DailyReportDue"
	HandlerPerformanceReviewShared = "notifications.subscribers.PerformanceReviewShared"
)

const sourceModulePeople = "people"

// PeopleSubscriber tells people about leave, attendance corrections, daily reports and reviews.
type PeopleSubscriber struct {
	create    command.CreateNotificationHandler
	approvers command.PeopleApproverResolver
	log       *slog.Logger
}

// NewPeopleSubscriber wires the subscriber. approvers and log are required.
func NewPeopleSubscriber(create command.CreateNotificationHandler, approvers command.PeopleApproverResolver, log *slog.Logger) *PeopleSubscriber {
	if approvers == nil || log == nil {
		panic("subscribers: NewPeopleSubscriber approvers and log required")
	}
	return &PeopleSubscriber{create: create, approvers: approvers, log: log}
}

// PeopleHandlers registers the People notices. Replay-safe: what happened stays true.
func PeopleHandlers(s *PeopleSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeaveRequested, s.HandleLeaveRequested)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeaveApproved, s.HandleLeaveApproved)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeaveRejected, s.HandleLeaveRejected)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCorrectionRequested, s.HandleCorrectionRequested)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCorrectionApproved, s.HandleCorrectionApproved)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCorrectionRejected, s.HandleCorrectionRejected)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerDailyReportReturned, s.HandleReportReturned)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerDailyReportDue, s.HandleReportDue)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPerformanceReviewShared, s.HandleReviewShared)),
	}
}

// HandleLeaveRequested tells the member's manager, or the approvers when they have none.
func (s *PeopleSubscriber) HandleLeaveRequested(ctx context.Context, e *peopleevents.LeaveRequestedV1) error {
	return s.ask(ctx, e.TenantIDClaim, e.MembershipID, e.ManagerMembershipID, permission.IdentityPermissions.People.Leave.ApproveAll,
		command.CreateNotificationCommand{
			Category: notification.CategoryLeaveRequest, Title: "Leave request to decide",
			Body:             fmt.Sprintf("Leave %s to %s waits for a decision.", e.FromDate, e.ToDate),
			SourceEntityType: SourceLeaveRequest, SourceEntityID: e.LeaveRequestID.String(),
		})
}

// HandleLeaveApproved tells the member.
func (s *PeopleSubscriber) HandleLeaveApproved(ctx context.Context, e *peopleevents.LeaveApprovedV1) error {
	return s.tell(ctx, e.TenantIDClaim, e.MembershipID, command.CreateNotificationCommand{
		Category: notification.CategoryLeaveDecided, Title: "Leave approved",
		Body:             fmt.Sprintf("Your leave %s to %s was approved.", e.FromDate, e.ToDate),
		SourceEntityType: SourceLeaveRequest, SourceEntityID: e.LeaveRequestID.String(),
	})
}

// HandleLeaveRejected tells the member, with the reason.
func (s *PeopleSubscriber) HandleLeaveRejected(ctx context.Context, e *peopleevents.LeaveRejectedV1) error {
	return s.tell(ctx, e.TenantIDClaim, e.MembershipID, command.CreateNotificationCommand{
		Category: notification.CategoryLeaveDecided, Title: "Leave rejected",
		Body:             fmt.Sprintf("Your leave %s to %s was rejected. Reason: %s", e.FromDate, e.ToDate, e.Reason),
		SourceEntityType: SourceLeaveRequest, SourceEntityID: e.LeaveRequestID.String(),
	})
}

// HandleCorrectionRequested tells the member's manager, or the approvers when they have none.
func (s *PeopleSubscriber) HandleCorrectionRequested(ctx context.Context, e *peopleevents.AttendanceCorrectionRequestedV1) error {
	return s.ask(ctx, e.TenantIDClaim, e.MembershipID, e.ManagerMembershipID, permission.IdentityPermissions.People.Attendance.ManageAll,
		command.CreateNotificationCommand{
			Category: notification.CategoryAttendanceCorrection, Title: "Attendance correction to decide",
			Body:             fmt.Sprintf("A correction for %s waits for a decision.", e.BusinessDate),
			SourceEntityType: SourceAttendanceCorrection, SourceEntityID: e.CorrectionID.String(),
		})
}

// HandleCorrectionApproved tells the member.
func (s *PeopleSubscriber) HandleCorrectionApproved(ctx context.Context, e *peopleevents.AttendanceCorrectionApprovedV1) error {
	return s.correctionDecided(ctx, e.TenantIDClaim, e.MembershipID, e.CorrectionID, "approved", e.BusinessDate)
}

// HandleCorrectionRejected tells the member.
func (s *PeopleSubscriber) HandleCorrectionRejected(ctx context.Context, e *peopleevents.AttendanceCorrectionRejectedV1) error {
	return s.correctionDecided(ctx, e.TenantIDClaim, e.MembershipID, e.CorrectionID, "rejected", e.BusinessDate)
}

func (s *PeopleSubscriber) correctionDecided(ctx context.Context, tenant, member, id uuid.UUID, outcome, date string) error {
	return s.tell(ctx, tenant, member, command.CreateNotificationCommand{
		Category: notification.CategoryAttendanceCorrectionDecided, Title: "Attendance correction " + outcome,
		Body:             fmt.Sprintf("Your correction for %s was %s.", date, outcome),
		SourceEntityType: SourceAttendanceCorrection, SourceEntityID: id.String(),
	})
}

// HandleReportReturned tells the member. A report may be returned more than once, so the time is part of the source.
func (s *PeopleSubscriber) HandleReportReturned(ctx context.Context, e *peopleevents.DailyReportReturnedV1) error {
	return s.tell(ctx, e.TenantIDClaim, e.MembershipID, command.CreateNotificationCommand{
		Category: notification.CategoryDailyReportReturned, Title: "Daily report returned",
		Body:             fmt.Sprintf("Your report for %s was returned: %s", e.BusinessDate, e.Comment),
		SourceEntityType: SourceDailyReport, SourceEntityID: fmt.Sprintf("%s:%d", e.DailyReportID, e.OccurredAtUTC.Unix()),
		CreatedByMembershipID: memberid.ID(e.ByMembershipID.String()),
	})
}

// HandleReportDue reminds the member.
func (s *PeopleSubscriber) HandleReportDue(ctx context.Context, e *peopleevents.DailyReportDueV1) error {
	return s.tell(ctx, e.TenantIDClaim, e.MembershipID, command.CreateNotificationCommand{
		Category: notification.CategoryDailyReportDue, Title: "Daily report due",
		Body:             fmt.Sprintf("Send your report for %s.", e.BusinessDate),
		SourceEntityType: SourceDailyReportDue, SourceEntityID: e.MembershipID.String() + ":" + e.BusinessDate,
	})
}

// HandleReviewShared tells the member.
func (s *PeopleSubscriber) HandleReviewShared(ctx context.Context, e *peopleevents.PerformanceReviewSharedV1) error {
	return s.tell(ctx, e.TenantIDClaim, e.MembershipID, command.CreateNotificationCommand{
		Category: notification.CategoryPerformanceReviewShared, Title: "Monthly review shared with you",
		Body:             "Open it to read and acknowledge.",
		SourceEntityType: SourcePerformanceReview, SourceEntityID: e.ReviewID.String(),
		CreatedByMembershipID: memberid.ID(e.ReviewerMembershipID.String()),
	})
}

func (s *PeopleSubscriber) tell(ctx context.Context, tenant, member uuid.UUID, cmd command.CreateNotificationCommand) error {
	cmd.TenantID, cmd.RecipientMembershipID = tenancy.ID(tenant.String()), memberid.ID(member.String())
	cmd.SourceModule = sourceModulePeople
	if _, err := s.create.Handle(ctx, cmd); err != nil {
		return fmt.Errorf("notifications people %s: %w", cmd.Category, err)
	}
	return nil
}

// ask sends a request notice to the manager, else to every approver the resolver names. A request nobody may
// decide is logged and acknowledged: retrying cannot make an approver appear.
func (s *PeopleSubscriber) ask(ctx context.Context, tenant, requester uuid.UUID, manager *uuid.UUID, perm string, cmd command.CreateNotificationCommand) error {
	cmd.CreatedByMembershipID = memberid.ID(requester.String())
	if manager != nil {
		return s.tell(ctx, tenant, *manager, cmd)
	}
	to, err := s.approvers.PeopleApprovers(ctx, tenancy.ID(tenant.String()), perm, cmd.CreatedByMembershipID)
	if err != nil {
		return fmt.Errorf("notifications people %s: approvers: %w", cmd.Category, err)
	}
	if len(to) == 0 {
		s.log.WarnContext(ctx, "notifications: a people request has nobody who may decide it", "tenant_id", tenant.String(), "category", cmd.Category)
	}
	for _, m := range to {
		id, err := uuid.Parse(m.String())
		if err != nil {
			return fmt.Errorf("notifications people: approver id: %w", err)
		}
		if err := s.tell(ctx, tenant, id, cmd); err != nil {
			return err
		}
	}
	return nil
}
