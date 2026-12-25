// Package service builds the People application: what it needs from other modules comes in through
// [Neighbours]. The host passes the real bridges, the component tests pass fakes (ADR 0062).
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/people/adapters"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/perfreview"
)

// Neighbours is what People reads of other modules.
type Neighbours struct {
	Team      app.TeamReader
	Directory attendance.Directory
	// Counts reads a member's activity figures (analytics) and Tasks their task figures.
	Counts dailyreport.CountsReader
	Tasks  query.TaskCounts

	Now func() time.Time
}

// NewApplication wires the module over its repositories and neighbours.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours) app.Application {
	policies := adapters.NewPolicyRepository(pool, tx)
	holidays := adapters.NewHolidayRepository(pool, tx)
	days := adapters.NewAttendanceRepository(pool, tx)
	newHolidayID := func() holiday.ID { return holiday.ID(ids.NewV7().String()) }
	newDayID := func() attendance.ID { return attendance.ID(ids.NewV7().String()) }
	// the market's civil time, until a company clock exists
	offset := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes

	corrections := adapters.NewCorrectionRepository(pool, tx)
	signIns := adapters.NewSignInRepository(pool, tx)
	correcting := command.Corrections{
		Repo: corrections, Days: days, Policies: policies, Staff: n.Directory, Tx: tx, Now: n.Now,
		NewID:    func() correction.ID { return correction.ID(ids.NewV7().String()) },
		NewDayID: newDayID, Offset: offset,
	}

	leaveTypes := adapters.NewLeaveTypeRepository(pool, tx)
	leaveAccounts := adapters.NewLeaveAccountRepository(pool, tx)
	newTypeID := func() leavetype.ID { return leavetype.ID(ids.NewV7().String()) }
	leave := command.Leave{
		Accounts: leaveAccounts, Types: leaveTypes, Policies: policies, Holidays: holidays, Staff: n.Directory,
		Now: n.Now, NewID: func() string { return ids.NewV7().String() }, Offset: offset,
	}
	balances := query.NewLeaveBalancesHandler(leaveTypes, leaveAccounts)

	reportRepo := adapters.NewReportRepository(pool, tx)
	reporting := command.Reports{
		Repo: reportRepo, Policies: policies, Staff: n.Directory, Counts: n.Counts, Now: n.Now, Offset: offset,
		NewID: func() dailyreport.ID { return dailyreport.ID(ids.NewV7().String()) },
	}
	reviewRepo := adapters.NewReviewRepository(pool, tx)
	newReviewID := func() perfreview.ID { return perfreview.ID(ids.NewV7().String()) }
	monthRegister := query.NewMonthRegisterHandler(days, policies, holidays, n.Directory, leaveAccounts, leaveTypes, n.Now, offset)

	return app.Application{
		Commands: app.Commands{
			ChangeWorkdayPolicy: command.NewChangeWorkdayPolicyHandler(policies, n.Now),
			AddHoliday:          command.NewAddHolidayHandler(holidays, n.Now, newHolidayID),
			RenameHoliday:       command.NewRenameHolidayHandler(holidays, n.Now),
			DeactivateHoliday:   command.NewDeactivateHolidayHandler(holidays, n.Now),
			ReactivateHoliday:   command.NewReactivateHolidayHandler(holidays, n.Now),
			StartDay:            command.NewStartDayHandler(days, policies, n.Now, newDayID, offset),
			EndDay:              command.NewEndDayHandler(days, n.Now, offset),
			RequestCorrection:   command.NewRequestCorrectionHandler(correcting),
			ApproveCorrection:   command.NewApproveCorrectionHandler(correcting),
			RejectCorrection:    command.NewRejectCorrectionHandler(corrections, n.Now),
			CancelCorrection:    command.NewCancelCorrectionHandler(corrections, n.Now),
			RecordSignIn:        command.NewRecordSignInHandler(signIns),
			AddLeaveType:        command.NewAddLeaveTypeHandler(leaveTypes, n.Now, newTypeID),
			ChangeLeaveType:     command.NewChangeLeaveTypeHandler(leaveTypes, n.Now),
			DeactivateLeaveType: command.NewDeactivateLeaveTypeHandler(leaveTypes, n.Now),
			ReactivateLeaveType: command.NewReactivateLeaveTypeHandler(leaveTypes, n.Now),
			ApplyLeave:          command.NewApplyLeaveHandler(leave),
			ApproveLeave:        command.NewApproveLeaveHandler(leave),
			RejectLeave:         command.NewRejectLeaveHandler(leave),
			CancelLeave:         command.NewCancelLeaveHandler(leave),
			AdjustLeave:         command.NewAdjustLeaveHandler(leave),
			GrantLeave:          command.NewGrantLeaveHandler(leave, leaveAccounts, tx),

			CreateReport:     command.NewCreateReportHandler(reporting),
			EditReport:       command.NewEditReportHandler(reporting),
			SubmitReport:     command.NewSubmitReportHandler(reporting),
			ApproveReport:    command.NewApproveReportHandler(reporting),
			ReturnReport:     command.NewReturnReportHandler(reporting),
			RemindReportsDue: command.NewRemindReportsDueHandler(policies, days, reportRepo, reportRepo, n.Now, offset),

			CreateReview:      command.NewCreateReviewHandler(reviewRepo, n.Now, newReviewID, offset),
			EditReview:        command.NewEditReviewHandler(reviewRepo, n.Now, newReviewID, offset),
			ShareReview:       command.NewShareReviewHandler(reviewRepo, n.Now, newReviewID, offset),
			AcknowledgeReview: command.NewAcknowledgeReviewHandler(reviewRepo, n.Now, newReviewID, offset),
		},
		Queries: app.Queries{
			Reports: query.NewReports(reportRepo, policies, n.Counts, n.Now, offset),
			Reviews: query.NewReviews(reviewRepo, n.Directory, monthRegister, reportRepo, policies, n.Counts, n.Now, offset),
			TeamToday: query.NewTeamTodayHandler(days, policies, holidays, n.Directory, leaveAccounts, leaveTypes,
				reportRepo, n.Counts, n.Tasks, n.Now, offset),
			GetWorkdayPolicy: query.NewGetWorkdayPolicyHandler(policies),
			ListHolidays:     query.NewListHolidaysHandler(holidays, n.Now, offset),
			Team:             n.Team,
			Today:            query.NewTodayHandler(days, policies, holidays, n.Now, offset),
			ListDays:         query.NewListDaysHandler(days),
			GetDay:           query.NewGetDayHandler(days),
			GetCorrection:    query.NewGetCorrectionHandler(corrections),
			ListCorrections:  query.NewListCorrectionsHandler(corrections),
			SignIns:          query.NewSignInsHandler(signIns),
			DayRegister:      query.NewDayRegisterHandler(days, policies, holidays, n.Directory, leaveAccounts, leaveTypes, signIns, n.Now, offset),
			MonthRegister:    monthRegister,
			Staff:            n.Directory,
			ListLeaveTypes:   query.NewListLeaveTypesHandler(leaveTypes),
			LeaveRequests:    query.NewLeaveRequestsHandler(leaveAccounts),
			GetLeaveRequest:  query.NewGetLeaveRequestHandler(leaveAccounts),
			OverlappingLeave: query.NewOverlappingLeaveHandler(leaveAccounts),
			LeaveBalances:    balances,
			LeavePreview:     query.NewLeavePreviewHandler(leaveTypes, leaveAccounts, policies, holidays, n.Now),
			BalanceRegister:  query.NewBalanceRegisterHandler(balances, n.Directory),
		},
	}
}
