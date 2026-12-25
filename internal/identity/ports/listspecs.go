package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the identity module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{permissionRequestsSpec, activitySpec, usersSpec}
}

const (
	permReqRequesterFilter = "requester"
	permReqRequesterView   = "requester" // ?role=requester
)

var permissionRequestsSpec = &listquery.ListSpec{
	Key:   pagination.ListIdentityPermissionRequests,
	Route: "GET /api/v1/permission-requests",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime},
	},
	// the requester's history is its own statement, newest first only
	ViewSorts: map[string][]string{permReqRequesterView: {"created:desc"}},
	Filters:   []string{permReqRequesterFilter, "created_from", "created_to"},
	PageKeys:  []string{permReqRequesterFilter},
	URLValues: map[string]listquery.Param{
		"created_from": listquery.Date(),
		"created_to":   listquery.Date(),
	},
}

const (
	activityModuleFilter = "module"
	activityRecordFilter = "record_id"
)

var activitySpec = &listquery.ListSpec{
	Key:      pagination.ListIdentityAuditEvents,
	Route:    "GET /api/v1/tenants/{tenantId}/audit/events",
	Sorts:    []listquery.SortOption{{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime}},
	Filters:  []string{"actor", "from", "to", activityModuleFilter, activityRecordFilter},
	PageKeys: []string{"actor"},
	URLValues: map[string]listquery.Param{
		"from":               listquery.Instant(),
		"to":                 listquery.Instant(),
		activityModuleFilter: listquery.Enum("analytics", "companysettings", "crm", "dispatch", "documents", "exports", "identity", "imports", "inventory", "notifications", "orders", "people", "platform", "purchase", "tasks"),
	},
}

// usersSpec is the team directory. Every sort pages by the last row's id: the statement reads that row's
// sort key again, so the cursor's time value serves only the unsorted default.
var usersSpec = &listquery.ListSpec{
	Key:   pagination.ListIdentityUsers,
	Route: "GET /api/v1/users",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "added", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "added", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "joined_on", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "joined_on", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters:  []string{"status", "reports_to", "manager", "role", "import_id", "q", "department", "employment_type"},
	PageKeys: []string{"reports_to", "role", "import_id", "department"},
	URLValues: map[string]listquery.Param{
		"status":          listquery.Enum("active", "inactive", "left", "all"),
		"manager":         listquery.Enum("none", "left"),
		"employment_type": listquery.Enum("full_time", "part_time", "contract", "intern"),
	},
}
