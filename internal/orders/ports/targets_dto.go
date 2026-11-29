package ports

// SalesTargetProductDto is a product line of a member's target: the boxes asked and sold.
type SalesTargetProductDto struct {
	ProductID string `json:"product_id"`
	Name      string `json:"name,omitzero"`
	TargetQty int64  `json:"target_qty"`
	SoldQty   int64  `json:"sold_qty"`
}

// SalesTargetNodeDto is one member of the targets tree.
type SalesTargetNodeDto struct {
	MembershipID string `json:"membership_id"`
	PersonID     string `json:"person_id"`
	Name         string `json:"name"`
	Active       bool   `json:"active"`
	ReportsTo    string `json:"reports_to,omitzero"`
	Depth        int    `json:"depth"`
	// TargetPaise is the member's own target, null when none is set.
	TargetPaise   *int64 `json:"target_paise"`
	AchievedPaise int64  `json:"achieved_paise"`
	// TeamTargetPaise and TeamAchievedPaise add the member's subtree, the member included.
	TeamTargetPaise   *int64                  `json:"team_target_paise"`
	TeamAchievedPaise int64                   `json:"team_achieved_paise"`
	Version           int                     `json:"version"`
	Products          []SalesTargetProductDto `json:"products"`
}

// SalesTargetsResponse is GET /sales-targets and the answer of PUT /sales-targets/{period}.
type SalesTargetsResponse struct {
	Basis string               `json:"basis"`
	From  string               `json:"from"`
	To    string               `json:"to"`
	AsOf  string               `json:"as_of"`
	Nodes []SalesTargetNodeDto `json:"nodes"`
}

// SetSalesTargetLine is a product line in a save.
type SetSalesTargetLine struct {
	ProductID string `json:"product_id"`
	Quantity  int64  `json:"quantity"`
}

// SetSalesTargetPlan is one member's plan in a save: value_paise null clears the value; lines
// omitted keeps the stored lines.
type SetSalesTargetPlan struct {
	MembershipID    string                `json:"membership_id"`
	ValuePaise      *int64                `json:"value_paise"`
	Lines           *[]SetSalesTargetLine `json:"lines,omitzero"`
	ExpectedVersion int                   `json:"expected_version"`
}

// SetSalesTargetsRequest is the body of PUT /sales-targets/{period}.
type SetSalesTargetsRequest struct {
	Reason string               `json:"reason,omitzero"`
	Plans  []SetSalesTargetPlan `json:"plans"`
}

// SalesTargetVersionDto is one version of a member-month's plan.
type SalesTargetVersionDto struct {
	Version       int                     `json:"version"`
	ValuePaise    *int64                  `json:"value_paise"`
	Products      []SalesTargetProductDto `json:"products"`
	ChangedBy     string                  `json:"changed_by,omitzero"`
	ChangedByName string                  `json:"changed_by_name,omitzero"`
	Reason        string                  `json:"reason,omitzero"`
	ChangedAt     string                  `json:"changed_at"`
}

// SalesTargetHistoryResponse is GET /sales-targets/{membershipId}/{period}/history.
type SalesTargetHistoryResponse struct {
	MembershipID string                  `json:"membership_id"`
	Period       string                  `json:"period"`
	Versions     []SalesTargetVersionDto `json:"versions"`
}

// TargetConflictResponse is the problem body of a refusal that names the member at fault,
// with the stored version on a version conflict.
type TargetConflictResponse struct {
	Type           string `json:"type"`
	Title          string `json:"title"`
	Status         int    `json:"status"`
	Detail         string `json:"detail,omitzero"`
	Error          string `json:"error"`
	Message        string `json:"message,omitzero"`
	MembershipID   string `json:"membership_id"`
	CurrentVersion int    `json:"current_version,omitzero"`
}
