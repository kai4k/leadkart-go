package ports

import "time"

// Leave error codes.
const (
	ErrCodeLeaveTypeNotFound    = "leave_type_not_found"
	ErrCodeLeaveTypeCodeTaken   = "leave_type_code_taken"
	ErrCodeLeaveTypeNameTaken   = "leave_type_name_taken"
	ErrCodeLeaveTypeInactive    = "leave_type_inactive"
	ErrCodeLeaveRequestNotFound = "leave_request_not_found"
	ErrCodeHalfDayNotAllowed    = "half_day_not_allowed"
	ErrCodeCrossesLeaveYear     = "crosses_leave_year"
	ErrCodeNoWorkingDays        = "no_working_days"
	ErrCodeLeaveOverlaps        = "leave_overlaps"
	ErrCodeInsufficientBalance  = "insufficient_balance"
	ErrCodeRequestNotPending    = "request_not_pending"
	ErrCodeLeaveStarted         = "leave_started"
)

// LeaveTypeDto is one kind of leave; quotas are half days.
type LeaveTypeDto struct {
	ID                      string `json:"id"`
	Code                    string `json:"code"`
	Name                    string `json:"name"`
	Paid                    bool   `json:"paid"`
	Unlimited               bool   `json:"unlimited"`
	YearlyQuotaHalfDays     int    `json:"yearly_quota_half_days"`
	CarryForwardMaxHalfDays int    `json:"carry_forward_max_half_days"`
	HalfDayAllowed          bool   `json:"half_day_allowed"`
	Active                  bool   `json:"active"`
}

// ListLeaveTypesResponse is every leave type.
type ListLeaveTypesResponse struct {
	Items   []LeaveTypeDto `json:"items"`
	HasMore bool           `json:"has_more"`
}

// CreateLeaveTypeRequest adds a leave type.
type CreateLeaveTypeRequest struct {
	Code                    string `json:"code"`
	Name                    string `json:"name"`
	Paid                    bool   `json:"paid"`
	Unlimited               bool   `json:"unlimited"`
	YearlyQuotaHalfDays     int    `json:"yearly_quota_half_days"`
	CarryForwardMaxHalfDays int    `json:"carry_forward_max_half_days"`
	HalfDayAllowed          bool   `json:"half_day_allowed"`
}

// PatchLeaveTypeRequest changes only the fields sent.
type PatchLeaveTypeRequest struct {
	Code                    *string `json:"code"`
	Name                    *string `json:"name"`
	Paid                    *bool   `json:"paid"`
	Unlimited               *bool   `json:"unlimited"`
	YearlyQuotaHalfDays     *int    `json:"yearly_quota_half_days"`
	CarryForwardMaxHalfDays *int    `json:"carry_forward_max_half_days"`
	HalfDayAllowed          *bool   `json:"half_day_allowed"`
}

// CreatedLeaveTypeResponse names the new type.
type CreatedLeaveTypeResponse struct {
	ID string `json:"id"`
}

// LeaveHolidayDto is a public holiday inside the asked dates.
type LeaveHolidayDto struct {
	Date string `json:"date"`
	Name string `json:"name"`
}

// LeavePreviewDto is what applying would do; refusal_code is absent when it would succeed.
type LeavePreviewDto struct {
	HalfDays               int               `json:"half_days"`
	HolidaysInRange        []LeaveHolidayDto `json:"holidays_in_range"`
	Unlimited              bool              `json:"unlimited"`
	AvailableAfterHalfDays int               `json:"available_after_half_days"`
	RefusalCode            string            `json:"refusal_code,omitzero"`
}

// ApplyLeaveRequest files the caller's own leave.
type ApplyLeaveRequest struct {
	LeaveTypeID string `json:"leave_type_id"`
	FromDate    string `json:"from_date"`
	ToDate      string `json:"to_date"`
	FromHalf    string `json:"from_half"`
	ToHalf      string `json:"to_half"`
	Reason      string `json:"reason"`
}

// CreatedLeaveRequestResponse names the new request.
type CreatedLeaveRequestResponse struct {
	ID string `json:"id"`
}

// LeaveDecisionRequest carries the reason of a rejection or cancellation.
type LeaveDecisionRequest struct {
	Reason string `json:"reason"`
}

// LeaveRequestDto is one request.
type LeaveRequestDto struct {
	ID                  string     `json:"id"`
	MembershipID        string     `json:"membership_id"`
	MemberName          string     `json:"member_name"`
	LeaveTypeID         string     `json:"leave_type_id"`
	FromDate            string     `json:"from_date"`
	ToDate              string     `json:"to_date"`
	FromHalf            string     `json:"from_half"`
	ToHalf              string     `json:"to_half"`
	HalfDays            int        `json:"half_days"`
	Reason              string     `json:"reason,omitzero"`
	State               string     `json:"state"`
	AppliedAt           time.Time  `json:"applied_at"`
	ManagerMembershipID string     `json:"manager_membership_id,omitzero"`
	DecidedBy           string     `json:"decided_by,omitzero"`
	DecidedAt           *time.Time `json:"decided_at,omitzero"`
	DecisionReason      string     `json:"decision_reason,omitzero"`
	CancelledBy         string     `json:"cancelled_by,omitzero"`
	CancelledAt         *time.Time `json:"cancelled_at,omitzero"`
	CancelReason        string     `json:"cancel_reason,omitzero"`
}

// LeaveBalanceDto is a member's standing in one type for one leave year.
type LeaveBalanceDto struct {
	LeaveTypeID        string `json:"leave_type_id"`
	GrantedHalfDays    int    `json:"granted_half_days"`
	CarriedHalfDays    int    `json:"carried_half_days"`
	CarriedOutHalfDays int    `json:"carried_out_half_days"`
	AdjustedHalfDays   int    `json:"adjusted_half_days"`
	TakenHalfDays      int    `json:"taken_half_days"`
	PendingHalfDays    int    `json:"pending_half_days"`
	AvailableHalfDays  int    `json:"available_half_days"`
}

// LeaveRequestDetailDto adds the requester's balance of the type and who else is off then.
type LeaveRequestDetailDto struct {
	LeaveRequestDto
	Balance     LeaveBalanceDto   `json:"balance"`
	Overlapping []LeaveRequestDto `json:"overlapping"`
}

// ListLeaveRequestsResponse is one page of requests.
type ListLeaveRequestsResponse struct {
	Items      []LeaveRequestDto `json:"items"`
	HasMore    bool              `json:"has_more"`
	NextCursor string            `json:"next_cursor,omitzero"`
}

// LeaveBalancesResponse is one member's leave year.
type LeaveBalancesResponse struct {
	Year         int               `json:"year"`
	MembershipID string            `json:"membership_id"`
	Types        []LeaveTypeDto    `json:"types"`
	Balances     []LeaveBalanceDto `json:"balances"`
}

// LeaveAdjustmentRequest moves a balance by hand.
type LeaveAdjustmentRequest struct {
	MembershipID string `json:"membership_id"`
	LeaveTypeID  string `json:"leave_type_id"`
	Year         int    `json:"year"`
	HalfDays     int    `json:"half_days"`
	Reason       string `json:"reason"`
}

// LeaveBalanceRegisterRowDto is one member's balances.
type LeaveBalanceRegisterRowDto struct {
	Member   RegisterMemberDto `json:"member"`
	Balances []LeaveBalanceDto `json:"balances"`
}

// LeaveBalanceRegisterResponse is the types and one page of members.
type LeaveBalanceRegisterResponse struct {
	Year       int                          `json:"year"`
	Types      []LeaveTypeDto               `json:"types"`
	Items      []LeaveBalanceRegisterRowDto `json:"items"`
	HasMore    bool                         `json:"has_more"`
	NextCursor string                       `json:"next_cursor,omitzero"`
}
