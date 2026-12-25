package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// ListSpecs are the module's list routes.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{
		daysSpec, correctionsSpec, signInsSpec, registerSpec, registerMonthSpec, leaveRequestsSpec, leaveBalancesSpec,
		dailyReportsSpec, reviewsSpec, reviewBoardSpec, teamTodaySpec,
	}
}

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

var correctionsSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleAttendanceCorrections,
	Route: "GET /api/v1/people/attendance-corrections",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "requested", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Desc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"box", "state", "member", "date_from", "date_to"},
	URLValues: map[string]listquery.Param{
		"box":       listquery.Enum("mine", "all", "to_decide"),
		"state":     listquery.Enum("pending", "approved", "rejected", "cancelled"),
		"member":    listquery.ID(),
		"date_from": listquery.Date(),
		"date_to":   listquery.Date(),
	},
}

var signInsSpec = &listquery.ListSpec{
	Key:     pagination.ListPeopleSignIns,
	Route:   "GET /api/v1/people/sign-ins",
	Sorts:   []listquery.SortOption{{Sort: listquery.Sort{Key: "at", Dir: listquery.Desc}, Kind: pagination.ValueTime}},
	Filters: []string{"member", "date_from", "date_to"},
	URLValues: map[string]listquery.Param{
		"member":    listquery.ID(),
		"date_from": listquery.Date(),
		"date_to":   listquery.Date(),
	},
}

var registerSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleAttendanceRegister,
	Route: "GET /api/v1/people/attendance-registers",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "started", Dir: listquery.Asc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "worked", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "status", Dir: listquery.Asc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"date", "status", "department", "designation", "manager", "q"},
	URLValues: map[string]listquery.Param{
		"date":    listquery.Date(),
		"status":  listquery.Enum(statusValues()...),
		"manager": listquery.ID(),
	},
}

var leaveRequestsSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleLeaveRequests,
	Route: "GET /api/v1/people/leave-requests",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "from", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "from", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "applied", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "applied", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"box", "state", "type", "member", "department", "from_from", "from_to", "q"},
	URLValues: map[string]listquery.Param{
		"box":       listquery.Enum("mine", "all", "to_decide"),
		"state":     listquery.Enum("pending", "approved", "rejected", "cancelled"),
		"type":      listquery.ID(),
		"member":    listquery.ID(),
		"from_from": listquery.Date(),
		"from_to":   listquery.Date(),
	},
}

var leaveBalancesSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleLeaveBalances,
	Route: "GET /api/v1/people/leave-balance-registers",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "available", Dir: listquery.Desc}, Kind: pagination.ValueNum},
	},
	Filters:   []string{"year", "type", "department", "q"},
	URLValues: map[string]listquery.Param{"type": listquery.ID()},
}

var registerMonthSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleAttendanceMonth,
	Route: "GET /api/v1/people/attendance-month-summaries",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "present", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "late", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "absent", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "leave", Dir: listquery.Desc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"month", "box", "department", "designation", "manager", "q"},
	URLValues: map[string]listquery.Param{
		"box":     listquery.Enum("mine", "all"),
		"manager": listquery.ID(),
	},
}

func statusValues() []string {
	out := make([]string, 0, len(attendance.Statuses()))
	for _, s := range attendance.Statuses() {
		out = append(out, string(s))
	}
	return out
}

var dailyReportsSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleDailyReports,
	Route: "GET /api/v1/people/daily-reports",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "date", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "submitted", Dir: listquery.Desc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"box", "state", "member", "date_from", "date_to"},
	URLValues: map[string]listquery.Param{
		"box":       listquery.Enum("mine", "all", "to_review"),
		"state":     listquery.Enum("draft", "submitted", "approved", "returned"),
		"member":    listquery.ID(),
		"date_from": listquery.Date(),
		"date_to":   listquery.Date(),
	},
}

var reviewsSpec = &listquery.ListSpec{
	Key:     pagination.ListPeopleReviews,
	Route:   "GET /api/v1/people/reviews",
	Sorts:   []listquery.SortOption{{Sort: listquery.Sort{Key: "period", Dir: listquery.Desc}, Kind: pagination.ValueTime}},
	Filters: []string{"box", "month", "state", "member"},
	URLValues: map[string]listquery.Param{
		"box":    listquery.Enum("mine", "team"),
		"state":  listquery.Enum("draft", "shared", "acknowledged"),
		"member": listquery.ID(),
	},
}

var reviewBoardSpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleReviewBoard,
	Route: "GET /api/v1/people/reviews/board",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "state", Dir: listquery.Asc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"month", "state", "department", "q"},
	URLValues: map[string]listquery.Param{
		"state": listquery.Enum("none", "draft", "shared", "acknowledged"),
	},
}

var teamTodaySpec = &listquery.ListSpec{
	Key:   pagination.ListPeopleTeamToday,
	Route: "GET /api/v1/people/team-today",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "started", Dir: listquery.Asc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "calls", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "overdue", Dir: listquery.Desc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"date", "status", "department", "manager", "q"},
	URLValues: map[string]listquery.Param{
		"date":    listquery.Date(),
		"status":  listquery.Enum(statusValues()...),
		"manager": listquery.ID(),
	},
}
