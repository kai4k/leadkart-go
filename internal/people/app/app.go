// Package app is the people module facade.
package app

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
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
}
