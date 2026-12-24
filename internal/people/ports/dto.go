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
)
