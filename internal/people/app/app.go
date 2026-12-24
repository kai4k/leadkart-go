// Package app is the people module facade.
package app

import (
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
)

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
}

// Queries aggregates the query handlers.
type Queries struct {
	GetWorkdayPolicy query.GetWorkdayPolicyHandler
	ListHolidays     query.ListHolidaysHandler
}
