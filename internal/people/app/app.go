// Package app is the people module facade.
package app

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// TeamReader walks the reporting tree.
type TeamReader interface {
	// Subtree returns the member and everyone under them.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// Application is the people facade.
type Application struct {
	Commands Commands
	Queries  Queries
}

// Commands aggregates the command handlers.
type Commands struct {
	ChangeWorkdayPolicy command.ChangeWorkdayPolicyHandler

	AddHoliday        command.AddHolidayHandler
	RenameHoliday     command.RenameHolidayHandler
	DeactivateHoliday command.DeactivateHolidayHandler
	ReactivateHoliday command.ReactivateHolidayHandler

	StartDay command.StartDayHandler
	EndDay   command.EndDayHandler

	RequestCorrection command.RequestCorrectionHandler
	ApproveCorrection command.ApproveCorrectionHandler
	RejectCorrection  command.RejectCorrectionHandler
	CancelCorrection  command.CancelCorrectionHandler
	RecordSignIn      command.RecordSignInHandler

	AddLeaveType        command.AddLeaveTypeHandler
	ChangeLeaveType     command.ChangeLeaveTypeHandler
	DeactivateLeaveType command.DeactivateLeaveTypeHandler
	ReactivateLeaveType command.ReactivateLeaveTypeHandler
	ApplyLeave          command.ApplyLeaveHandler
	ApproveLeave        command.ApproveLeaveHandler
	RejectLeave         command.RejectLeaveHandler
	CancelLeave         command.CancelLeaveHandler
	AdjustLeave         command.AdjustLeaveHandler
	GrantLeave          command.GrantLeaveHandler

	CreateReport     command.CreateReportHandler
	EditReport       command.EditReportHandler
	SubmitReport     command.SubmitReportHandler
	ApproveReport    command.ApproveReportHandler
	ReturnReport     command.ReturnReportHandler
	RemindReportsDue command.RemindReportsDueHandler

	CreateReview      command.CreateReviewHandler
	EditReview        command.EditReviewHandler
	ShareReview       command.ShareReviewHandler
	AcknowledgeReview command.AcknowledgeReviewHandler
}

// Queries aggregates the query handlers.
type Queries struct {
	// Team answers who the caller reaches, for another member's days.
	Team             TeamReader
	GetWorkdayPolicy query.GetWorkdayPolicyHandler
	ListHolidays     query.ListHolidaysHandler
	Today            query.TodayHandler
	ListDays         query.ListDaysHandler
	GetDay           query.GetDayHandler
	GetCorrection    query.GetCorrectionHandler
	ListCorrections  query.ListCorrectionsHandler
	SignIns          query.SignInsHandler
	DayRegister      query.DayRegisterHandler
	MonthRegister    query.MonthRegisterHandler
	ListLeaveTypes   query.ListLeaveTypesHandler
	LeaveRequests    query.LeaveRequestsHandler
	GetLeaveRequest  query.GetLeaveRequestHandler
	OverlappingLeave query.OverlappingLeaveHandler
	LeaveBalances    query.LeaveBalancesHandler
	LeavePreview     query.LeavePreviewHandler
	BalanceRegister  query.BalanceRegisterHandler
	Reports          query.Reports
	Reviews          query.Reviews
	TeamToday        query.TeamTodayHandler
	// Staff answers who a member is and their rank, for the manager's reach and names.
	Staff attendance.Directory
}
