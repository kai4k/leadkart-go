package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// ReportingChangeView is one row of a member's reporting-line history (ADR 0076 L12).
type ReportingChangeView struct {
	ID                string
	PreviousManagerID string // empty: the member had no manager
	ManagerID         string // empty: the change cleared the manager
	// ChangedBy is the member of this company who made the change; empty when BySupport.
	ChangedBy string
	// BySupport is true when platform staff made the change. The company sees that support acted,
	// never which operator: the operator's person is not part of this view.
	BySupport bool
	Reason    string
	BatchID   string
	ChangedAt time.Time
}

// GetReportingHistoryQuery asks for one member's history, newest first, one keyset page.
type GetReportingHistoryQuery struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Cursor       pagination.Cursor
	PageSize     int
}

// GetReportingHistoryHandler reads a member's reporting-line history. The route's gate
// (identity.users.view, or the member themself) is the port's job.
type GetReportingHistoryHandler struct {
	memberships MemberReader
	history     membership.ReportingHistory
}

// NewGetReportingHistoryHandler wires the handler.
func NewGetReportingHistoryHandler(m MemberReader, h membership.ReportingHistory) GetReportingHistoryHandler {
	if m == nil || h == nil {
		panic("query: NewGetReportingHistoryHandler memberships and history required")
	}
	return GetReportingHistoryHandler{memberships: m, history: h}
}

// Handle returns one page, or [membership.ErrNotFound] when the member is not in the company
// (active or inactive: a leaver's history stays readable).
func (h GetReportingHistoryHandler) Handle(ctx context.Context, q GetReportingHistoryQuery) (pagination.Page[ReportingChangeView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[ReportingChangeView]{}, errors.New("get_reporting_history: tenant id required")
	}
	if q.MembershipID.IsZero() {
		return pagination.Page[ReportingChangeView]{}, errors.New("get_reporting_history: membership id required")
	}
	if _, err := h.memberships.GetByID(ctx, q.TenantID, q.MembershipID); err != nil {
		return pagination.Page[ReportingChangeView]{}, fmt.Errorf("get_reporting_history: load member: %w", err)
	}
	pageSize := pagination.ClampPageSize(q.PageSize)
	beforeAt, beforeID := q.Cursor.SortValue, q.Cursor.ID
	if beforeID == "" && beforeAt.IsZero() {
		beforeAt, beforeID = pagination.FirstPageSortValue(), pagination.FirstPageID
	}
	rows, err := h.history.ListForMember(ctx, q.TenantID, q.MembershipID, beforeAt, beforeID, pageSize+1)
	if err != nil {
		return pagination.Page[ReportingChangeView]{}, fmt.Errorf("get_reporting_history: %w", err)
	}
	views := make([]ReportingChangeView, 0, len(rows))
	for _, r := range rows {
		views = append(views, ReportingChangeView{
			ID: r.ID, PreviousManagerID: r.PreviousManagerID.String(), ManagerID: r.ManagerID.String(),
			ChangedBy: r.ChangedBy.String(), BySupport: r.ByPlatformStaff(),
			Reason: r.Reason, BatchID: r.BatchID, ChangedAt: r.ChangedAt.UTC(),
		})
	}
	return pagination.BuildPage(views, pageSize, pagination.BindTenant(pagination.ListIdentityReportingHistory, q.TenantID), func(v ReportingChangeView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.ChangedAt, ID: v.ID}
	})
}
