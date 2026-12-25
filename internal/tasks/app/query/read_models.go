package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// The read models the query handlers read work items through (a one-method model is a …er). Each
// names only the one read its handler makes, so a handler cannot reach the Repository's writes;
// the pg repository binds to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// WorkItemLoader loads one work item.
type WorkItemLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id workitem.ID) (*workitem.WorkItem, error)
}

// WorkItemLister lists a page of work items.
type WorkItemLister interface {
	ListPage(ctx context.Context, tenantID tenancy.ID, filter workitem.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*workitem.WorkItem], error)
}

// DashboardCounter tallies the dashboard counts of a scope as of a moment.
type DashboardCounter interface {
	CountDashboard(ctx context.Context, tenantID tenancy.ID, visibleMembershipIDs []string, alsoAssignedBy string, asOf time.Time) (workitem.DashboardCounts, error)
}

// OpenCounter counts one member's open work items by state.
type OpenCounter interface {
	CountOpenByState(ctx context.Context, tenantID tenancy.ID, assignee string) (workitem.OpenCounts, error)
}

// ReviewCounter counts what waits on a reviewer.
type ReviewCounter interface {
	CountToReview(ctx context.Context, tenantID tenancy.ID, reviewer string) (int64, error)
}

// AssigneeCounter counts the open work of a set of members.
type AssigneeCounter interface {
	CountsByAssignee(ctx context.Context, tenantID tenancy.ID, members []string) (map[string]workitem.MemberCounts, error)
}
