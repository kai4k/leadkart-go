// wire_people.go — the composition root of the People module (roadmap P-1 to P-4).

package host

import (
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/ids"

	peopleadapters "github.com/leadkart/leadkart-go/internal/people/adapters"
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peoplecommand "github.com/leadkart/leadkart-go/internal/people/app/command"
	peoplequery "github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
)

// WirePeople wires the People module.
func WirePeople(deps Deps) peopleapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	policies := peopleadapters.NewPolicyRepository(pool, tx)
	holidays := peopleadapters.NewHolidayRepository(pool, tx)
	newHolidayID := func() holiday.ID { return holiday.ID(ids.NewV7().String()) }
	// the market's civil time, until a company clock exists
	offset := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes

	days := peopleadapters.NewAttendanceRepository(pool, tx)
	newDayID := func() attendance.ID { return attendance.ID(ids.NewV7().String()) }

	return peopleapp.Application{
		Commands: peopleapp.Commands{
			ChangeWorkdayPolicy: peoplecommand.NewChangeWorkdayPolicyHandler(policies, now),
			AddHoliday:          peoplecommand.NewAddHolidayHandler(holidays, now, newHolidayID),
			RenameHoliday:       peoplecommand.NewRenameHolidayHandler(holidays, now),
			DeactivateHoliday:   peoplecommand.NewDeactivateHolidayHandler(holidays, now),
			ReactivateHoliday:   peoplecommand.NewReactivateHolidayHandler(holidays, now),
			StartDay:            peoplecommand.NewStartDayHandler(days, policies, now, newDayID, offset),
			EndDay:              peoplecommand.NewEndDayHandler(days, now, offset),
		},
		Queries: peopleapp.Queries{
			GetWorkdayPolicy: peoplequery.NewGetWorkdayPolicyHandler(policies),
			ListHolidays:     peoplequery.NewListHolidaysHandler(holidays, now, offset),
			Team:             NewProductionHierarchyReader(tx),
			Today:            peoplequery.NewTodayHandler(days, policies, holidays, now, offset),
			ListDays:         peoplequery.NewListDaysHandler(days),
			GetDay:           peoplequery.NewGetDayHandler(days),
		},
	}
}
