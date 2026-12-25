package ports

import "github.com/leadkart/leadkart-go/internal/common/httpanswer"

// ActivityTargetsResponse is the grid of one month or quarter.
type ActivityTargetsResponse struct {
	Period  string                     `json:"period"`
	Months  []string                   `json:"months"`
	Members []ActivityTargetsMemberDto `json:"members"`
}

// ActivityTargetsMemberDto is one row, in reporting-forest preorder. Targets and Achieved are keyed
// by metric; a metric with no value is absent.
type ActivityTargetsMemberDto struct {
	MembershipID string           `json:"membership_id"`
	Name         string           `json:"name"`
	ReportsTo    string           `json:"reports_to"`
	Depth        int              `json:"depth"`
	CanSet       bool             `json:"can_set"`
	Version      int              `json:"version"`
	Targets      map[string]int64 `json:"targets"`
	Achieved     map[string]int64 `json:"achieved"`
}

// SetActivityTargetsRequest is the grid save of one month.
type SetActivityTargetsRequest struct {
	Plans []SetActivityTargetPlan `json:"plans"`
}

// SetActivityTargetPlan is one member's changes: a null value clears a metric.
type SetActivityTargetPlan struct {
	MembershipID string            `json:"membership_id"`
	Version      int               `json:"version"`
	Targets      map[string]*int64 `json:"targets"`
}

// ActivityTargetRefusalResponse is a refusal that names the member at fault.
type ActivityTargetRefusalResponse struct {
	httpanswer.Problem
	MembershipID   string `json:"membership_id"`
	CurrentVersion *int   `json:"current_version,omitzero"`
}
