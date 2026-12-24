package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the module's list routes.
func ListSpecs() []*listquery.ListSpec { return []*listquery.ListSpec{daysSpec} }

var daysSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleAttendanceDays,
	Route: "GET /api/v1/people/attendance-days",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"member", "date_from", "date_to"},
	URLValues: map[string]listquery.Param{
		"member":    listquery.ID(),
		"date_from": listquery.Date(),
		"date_to":   listquery.Date(),
	},
}
