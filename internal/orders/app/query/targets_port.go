package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PlanRow is one stored plan.
type PlanRow struct {
	MembershipID string
	Period       string
	ValuePaise   *int64
	Version      int
	UpdatedBy    string
	UpdatedAt    time.Time
}

// PlanLineRow is one product line of a stored plan.
type PlanLineRow struct {
	MembershipID string
	Period       string
	ProductID    string
	Quantity     int64
}

// MemberProductQty is boxes sold by a member of one product.
type MemberProductQty struct {
	MembershipID string
	ProductID    string
	Quantity     int64
}

// BoardRequest is one read of the targets board: the plans of the months, what the members
// achieved in the window, and the boxes of the products the plans name.
type BoardRequest struct {
	// Basis is the company's targets.basis (commercepolicy.TargetsBilled or TargetsBooked).
	Basis string
	// PeriodFrom and PeriodTo are the months (YYYY-MM, inclusive) whose plans are read.
	PeriodFrom, PeriodTo string
	// From and To bound the achievement: [From, To).
	From, To time.Time
	// Members are the members in scope; All reads the whole company and ignores Members.
	Members []string
	All     bool
}

// BoardData is what [BoardRequest] read, in one transaction.
type BoardData struct {
	Plans []PlanRow
	Lines []PlanLineRow
	// Achieved is paise per seller membership.
	Achieved map[string]int64
	Products []MemberProductQty
}

// HistoryLine is a product line in a history row: the shape the history's lines are stored in
// (the adapter writes and reads exactly this).
type HistoryLine struct {
	ProductID string `json:"product_id"`
	Quantity  int64  `json:"quantity"`
}

// HistoryRow is one version of a plan.
type HistoryRow struct {
	Version    int
	ValuePaise *int64
	Lines      []HistoryLine
	// ChangedBy is empty when platform staff made the change.
	ChangedBy string
	Reason    string
	ChangedAt time.Time
}

// TargetReader reads the targets board. The adapter lives in orders/adapters.
type TargetReader interface {
	Board(ctx context.Context, tenantID tenancy.ID, req BoardRequest) (BoardData, error)
	History(ctx context.Context, tenantID tenancy.ID, member, period string) ([]HistoryRow, error)
	// SetMembers answers which of the members have a target for one month: a plan with a value
	// or with product lines (a cleared plan is none).
	SetMembers(ctx context.Context, tenantID tenancy.ID, period string, members []string) (map[string]bool, error)
}
