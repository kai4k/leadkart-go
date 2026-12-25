// Package ports holds the people module's HTTP routes.
package ports

import "time"

// WorkdayPolicyDto is the company's workday rules; version is what the next change names in
// expected_version. Minutes are minutes of the business day.
type WorkdayPolicyDto struct {
	Version           int64 `json:"version"`
	WorkStartMinute   int   `json:"work_start_minute"`
	LateGraceMinutes  int   `json:"late_grace_minutes"`
	HalfDayMinMinutes int   `json:"half_day_min_minutes"`
	FullDayMinMinutes int   `json:"full_day_min_minutes"`
	WeeklyOffWeekdays []int `json:"weekly_off_weekdays"`
	SaturdayOffWeeks  []int `json:"saturday_off_weeks"`
	// LeaveYearStartMonth is 1 to 12.
	LeaveYearStartMonth int `json:"leave_year_start_month"`
	// ReportMode is off, optional or required.
	ReportMode string `json:"report_mode"`
	// ReportDueMinute is a minute of the business day.
	ReportDueMinute int       `json:"report_due_minute"`
	UpdatedAt       time.Time `json:"updated_at,omitzero"`
}

// PatchWorkdayPolicyRequest changes only the settings sent. Weekdays are 0 (Sunday) to 6.
type PatchWorkdayPolicyRequest struct {
	ExpectedVersion   *int64 `json:"expected_version"`
	WorkStartMinute   *int   `json:"work_start_minute"`
	LateGraceMinutes  *int   `json:"late_grace_minutes"`
	HalfDayMinMinutes *int   `json:"half_day_min_minutes"`
	FullDayMinMinutes *int   `json:"full_day_min_minutes"`
	WeeklyOffWeekdays *[]int `json:"weekly_off_weekdays"`
	SaturdayOffWeeks  *[]int `json:"saturday_off_weeks"`

	LeaveYearStartMonth *int    `json:"leave_year_start_month"`
	ReportMode          *string `json:"report_mode"`
	ReportDueMinute     *int    `json:"report_due_minute"`
}

// HolidayDto is one day of the holiday calendar. An inactive day is kept with its reason.
type HolidayDto struct {
	ID                 string `json:"id"`
	OnDate             string `json:"on_date"`
	Name               string `json:"name"`
	Kind               string `json:"kind"`
	Active             bool   `json:"active"`
	DeactivationReason string `json:"deactivation_reason,omitzero"`
}

// ListHolidaysResponse is one year's holidays in date order.
type ListHolidaysResponse struct {
	Items   []HolidayDto `json:"items"`
	HasMore bool         `json:"has_more"`
}

// CreateHolidayRequest adds a holiday; on_date is YYYY-MM-DD, kind public or optional.
type CreateHolidayRequest struct {
	OnDate string `json:"on_date"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
}

// CreatedHolidayResponse answers a create.
type CreatedHolidayResponse struct {
	ID string `json:"id"`
}

// RenameHolidayRequest renames a holiday.
type RenameHolidayRequest struct {
	Name string `json:"name"`
}

// DeactivateHolidayRequest says why a holiday is taken out.
type DeactivateHolidayRequest struct {
	Reason string `json:"reason"`
}

// Error codes.
const (
	ErrCodeInvalidBody      = "invalid_body"
	ErrCodeInvalidID        = "invalid_id"
	ErrCodeInvalidQuery     = "invalid_query"
	ErrCodeValidationFailed = "validation_failed"
	ErrCodeUnauthenticated  = "unauthenticated"
	ErrCodeInternalError    = "internal_error"
	ErrCodeVersionConflict  = "version_conflict"
	ErrCodeHolidayDateTaken = "holiday_date_taken"
	ErrCodeHolidayNotFound  = "holiday_not_found"

	ErrCodeMembershipRequired      = "membership_required"
	ErrCodeDayAlreadyStarted       = "day_already_started"
	ErrCodeDayNotStarted           = "day_not_started"
	ErrCodeDayAlreadyEnded         = "day_already_ended"
	ErrCodeDayNotFound             = "attendance_day_not_found"
	ErrCodeEndBeforeStart          = "end_before_start"
	ErrCodeCorrectionNotFound      = "correction_not_found"
	ErrCodeCorrectionPending       = "correction_pending"
	ErrCodeCorrectionNotPending    = "correction_not_pending"
	ErrCodeSelfDecision            = "self_decision"
	ErrCodeNotReviewer             = "not_reviewer"
	ErrCodeOutsideCorrectionWindow = "outside_correction_window"
	ErrCodeTooManyMembers          = "too_many_members"
)

// DayNoteRequest starts or ends the caller's day.
type DayNoteRequest struct {
	Note string `json:"note,omitempty"`
}

// TodayDto is the caller's business day.
type TodayDto struct {
	BusinessDate    string     `json:"business_date"`
	State           string     `json:"state"`
	StartedAt       *time.Time `json:"started_at,omitzero"`
	EndedAt         *time.Time `json:"ended_at,omitzero"`
	Late            bool       `json:"late"`
	LateMinutes     int        `json:"late_minutes"`
	WorkedMinutes   int        `json:"worked_minutes"`
	WorkStartMinute int        `json:"work_start_minute"`
	Holiday         string     `json:"holiday,omitempty"`
	WeeklyOff       bool       `json:"weekly_off"`
}

// AttendanceDayDto is one stored day.
type AttendanceDayDto struct {
	ID            string     `json:"id"`
	MembershipID  string     `json:"membership_id"`
	BusinessDate  string     `json:"business_date"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitzero"`
	Late          bool       `json:"late"`
	LateMinutes   int        `json:"late_minutes"`
	WorkedMinutes int        `json:"worked_minutes"`
	StartNote     string     `json:"start_note"`
	EndNote       string     `json:"end_note"`
}

// ListAttendanceDaysResponse is one page of days.
type ListAttendanceDaysResponse struct {
	Items      []AttendanceDayDto `json:"items"`
	HasMore    bool               `json:"has_more"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

// CreatedCorrectionResponse names the new correction.
type CreatedCorrectionResponse struct {
	ID string `json:"id"`
}

// RequestCorrectionRequest asks for one day's times; no membership_id means the caller's own day.
type RequestCorrectionRequest struct {
	MembershipID string     `json:"membership_id"`
	BusinessDate string     `json:"business_date"`
	StartedAt    *time.Time `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at"`
	Reason       string     `json:"reason"`
}

// RejectCorrectionRequest carries why.
type RejectCorrectionRequest struct {
	Reason string `json:"reason"`
}

// CorrectionDto is one correction.
type CorrectionDto struct {
	ID                  string     `json:"id"`
	MembershipID        string     `json:"membership_id"`
	MemberName          string     `json:"member_name"`
	BusinessDate        string     `json:"business_date"`
	StartedAt           *time.Time `json:"started_at,omitzero"`
	EndedAt             *time.Time `json:"ended_at,omitzero"`
	Reason              string     `json:"reason"`
	State               string     `json:"state"`
	RequestedBy         string     `json:"requested_by"`
	RequestedAt         time.Time  `json:"requested_at"`
	ManagerMembershipID string     `json:"manager_membership_id,omitempty"`
	DecidedBy           string     `json:"decided_by,omitempty"`
	DecidedAt           *time.Time `json:"decided_at,omitzero"`
	DecisionReason      string     `json:"decision_reason,omitempty"`
}

// ListCorrectionsResponse is one page of corrections.
type ListCorrectionsResponse struct {
	Items      []CorrectionDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// SignInDto is one sign-in.
type SignInDto struct {
	SignedInAt time.Time `json:"signed_in_at"`
}

// ListSignInsResponse is one page of sign-ins.
type ListSignInsResponse struct {
	Items      []SignInDto `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// AttendanceDayDetailDto is one day with that date's corrections and sign-ins.
type AttendanceDayDetailDto struct {
	AttendanceDayDto
	Corrections []CorrectionDto `json:"corrections"`
	SignIns     []SignInDto     `json:"sign_ins"`
}

// RegisterMemberDto names a row's member.
type RegisterMemberDto struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Designation string `json:"designation"`
	Department  string `json:"department"`
}

// DayRegisterRowDto is one member on the date.
type DayRegisterRowDto struct {
	Member        RegisterMemberDto `json:"member"`
	Status        string            `json:"status"`
	StartedAt     *time.Time        `json:"started_at,omitzero"`
	EndedAt       *time.Time        `json:"ended_at,omitzero"`
	LateMinutes   int               `json:"late_minutes"`
	WorkedMinutes int               `json:"worked_minutes"`
	FirstSignInAt *time.Time        `json:"first_sign_in_at,omitzero"`
	ReportState   string            `json:"report_state,omitempty"`
	LeaveTypeCode string            `json:"leave_type_code,omitempty"`
}

// DayRegisterSummaryDto counts members by status.
type DayRegisterSummaryDto struct {
	ByStatus map[string]int `json:"by_status"`
}

// DayRegisterResponse is one page of a date's register.
type DayRegisterResponse struct {
	BusinessDate string                `json:"business_date"`
	Items        []DayRegisterRowDto   `json:"items"`
	HasMore      bool                  `json:"has_more"`
	NextCursor   string                `json:"next_cursor,omitempty"`
	Summary      DayRegisterSummaryDto `json:"summary"`
}

// MonthDayDto is one cell; status is empty for a working day still ahead.
type MonthDayDto struct {
	Date        string `json:"date"`
	Status      string `json:"status"`
	LateMinutes int    `json:"late_minutes,omitempty"`
	// LeaveTypeCode is set on a leave day.
	LeaveTypeCode string `json:"leave_type_code,omitempty"`
}

// MonthTotalsDto counts days; present includes late ones.
type MonthTotalsDto struct {
	Present       int     `json:"present"`
	Late          int     `json:"late"`
	HalfDays      int     `json:"half_days"`
	Absent        int     `json:"absent"`
	LeaveDays     float64 `json:"leave_days"`
	WorkedMinutes int     `json:"worked_minutes"`
}

// MonthRowDto is one member's month.
type MonthRowDto struct {
	Member RegisterMemberDto `json:"member"`
	Days   []MonthDayDto     `json:"days"`
	MonthTotalsDto
}

// MonthSummaryDto totals the members the filters keep, and the month's days off.
type MonthSummaryDto struct {
	MonthTotalsDto
	Holidays   int `json:"holidays"`
	WeeklyOffs int `json:"weekly_offs"`
}

// MonthRegisterResponse is one page of a month's register.
type MonthRegisterResponse struct {
	Month      string          `json:"month"`
	Items      []MonthRowDto   `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitempty"`
	Summary    MonthSummaryDto `json:"summary"`
}
