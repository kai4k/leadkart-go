package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/listquery"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// The read models of the query handlers (design 2026-12-12 M3): each handler declares the one read it
// makes, and the module's repositories satisfy it structurally; a handler never names a domain Repository.

// AssignmentHistoryLister reads one page of a lead's assignment history, newest first.
type AssignmentHistoryLister interface {
	ListPageByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*assignmenthistory.Entry], error)
}

// CallLogLister reads one page of a lead's call log, newest first.
type CallLogLister interface {
	ListPageByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*calllog.CallLog], error)
}

// LeadNoteLister reads one page of a lead's notes, newest first.
type LeadNoteLister interface {
	ListPageByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*leadnote.LeadNote], error)
}

// LeadLoader reads one lead of the company; [crmlead.ErrNotFound] when it has none.
type LeadLoader interface {
	GetListed(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) (crmlead.Listed, error)
}

// LeadPager reads one keyset page of the company's leads under a filter.
type LeadPager interface {
	ListSorted(ctx context.Context, tenantID tenancy.ID, filter crmlead.ListFilter, sort listquery.Sort, cursor pagination.Cursor, pageSize int) (pagination.Page[crmlead.Listed], error)
	// CountCapped counts the leads the filter keeps, reading at most limit of them.
	CountCapped(ctx context.Context, tenantID tenancy.ID, filter crmlead.ListFilter, limit int) (int, error)
}

// ReminderLoader reads one reminder of the company; [reminder.ErrNotFound] when it has none.
type ReminderLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id reminder.ID) (*reminder.Reminder, error)
}

// BusinessDayReader answers the company's civil-time offset from UTC in minutes (its commerce policy's business
// day): the list turns a civil date into the instants it spans there. The composition root binds it to
// the commerce policy Orders keeps (internal/host/bridges).
type BusinessDayReader interface {
	OffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error)
}
