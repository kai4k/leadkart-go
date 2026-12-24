// Package ports holds the people module's HTTP routes.
package ports

import "time"

// WorkdayPolicyDto is the company's workday rules; version is what the next change names in
// expected_version. Minutes are minutes of the business day.
type WorkdayPolicyDto struct {
	Version           int64     `json:"version"`
	WorkStartMinute   int       `json:"work_start_minute"`
	LateGraceMinutes  int       `json:"late_grace_minutes"`
	HalfDayMinMinutes int       `json:"half_day_min_minutes"`
	FullDayMinMinutes int       `json:"full_day_min_minutes"`
	WeeklyOffWeekdays []int     `json:"weekly_off_weekdays"`
	SaturdayOffWeeks  []int     `json:"saturday_off_weeks"`
	UpdatedAt         time.Time `json:"updated_at,omitzero"`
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

	ErrCodeMembershipRequired = "membership_required"
	ErrCodeDayAlreadyStarted  = "day_already_started"
	ErrCodeDayNotStarted      = "day_not_started"
	ErrCodeDayAlreadyEnded    = "day_already_ended"
	ErrCodeDayNotFound        = "attendance_day_not_found"
)

// DayNoteRequest starts or ends the caller's day.
type DayNoteRequest struct {
	Note string `json:"note,omitempty"`
}

// TodayDto is the caller's business day.
type TodayDto struct {
	BusinessDate    string     `json:"business_date"`
	State           string     `json:"state"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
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
	EndedAt       *time.Time `json:"ended_at,omitempty"`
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
