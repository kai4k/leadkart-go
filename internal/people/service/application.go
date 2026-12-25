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
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
)

// Neighbours is what People reads of other modules.
type Neighbours struct {
	Team      app.TeamReader
	Directory attendance.Directory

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
		},
		Queries: app.Queries{
			GetWorkdayPolicy: query.NewGetWorkdayPolicyHandler(policies),
			ListHolidays:     query.NewListHolidaysHandler(holidays, n.Now, offset),
			Team:             n.Team,
			Today:            query.NewTodayHandler(days, policies, holidays, n.Now, offset),
			ListDays:         query.NewListDaysHandler(days),
			GetDay:           query.NewGetDayHandler(days),
			GetCorrection:    query.NewGetCorrectionHandler(corrections),
			ListCorrections:  query.NewListCorrectionsHandler(corrections),
			SignIns:          query.NewSignInsHandler(signIns),
			DayRegister:      query.NewDayRegisterHandler(days, policies, holidays, n.Directory, signIns, n.Now, offset),
			MonthRegister:    query.NewMonthRegisterHandler(days, policies, holidays, n.Directory, n.Now, offset),
			Staff:            n.Directory,
		},
	}
}
