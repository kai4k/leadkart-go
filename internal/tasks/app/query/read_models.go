package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// The read models the query handlers read work items through (a one-method model is a …er). Each
// names only the one read its handler makes, so a handler cannot reach the Repository's writes;
// the pg repository binds to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// WorkItemLoader loads one work item.
type WorkItemLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id workitem.ID) (*workitem.WorkItem, error)
}

// WorkItemLister lists a page of work items.
type WorkItemLister interface {
	ListPage(ctx context.Context, tenantID tenant.ID, filter workitem.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*workitem.WorkItem], error)
}

// DashboardCounter tallies the dashboard counts of a scope as of a moment.
type DashboardCounter interface {
	CountDashboard(ctx context.Context, tenantID tenant.ID, visibleMembershipIDs []string, alsoAssignedBy string, asOf time.Time) (workitem.DashboardCounts, error)
}

// OpenCounter counts one member's open work items by state.
type OpenCounter interface {
	CountOpenByState(ctx context.Context, tenantID tenant.ID, assignee string) (workitem.OpenCounts, error)
}
