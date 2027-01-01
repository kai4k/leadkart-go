package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
)

// RecurrenceDto is how often a series repeats.
type RecurrenceDto struct {
	Kind string `json:"kind"`
	// Weekdays is read by weekly only: 0 is Sunday, 6 is Saturday.
	Weekdays []int `json:"weekdays,omitzero"`
	// MonthDay is read by monthly only: 1 to 31, past the month's end its last day.
	MonthDay int `json:"month_day,omitzero"`
}

func (r RecurrenceDto) domain() taskseries.Recurrence {
	out := taskseries.Recurrence{Kind: taskseries.Kind(r.Kind), MonthDay: r.MonthDay}
	for _, d := range r.Weekdays {
		out.Weekdays = append(out.Weekdays, time.Weekday(d))
	}
	return out
}

// TaskSeriesRequest is the body of POST /api/v1/tasks/series and of PATCH …/{seriesId}, where an absent field
// is left as it is.
type TaskSeriesRequest struct {
	Title                  *string        `json:"title,omitzero"`
	Description            *string        `json:"description,omitzero"`
	Type                   *string        `json:"type,omitzero"`
	Priority               *string        `json:"priority,omitzero"`
	AssignedToMembershipID *string        `json:"assigned_to_membership_id,omitzero"`
	ReviewRequired         *bool          `json:"review_required,omitzero"`
	ReviewerMembershipID   *string        `json:"reviewer_membership_id,omitzero"`
	Recurrence             *RecurrenceDto `json:"recurrence,omitzero"`
	// DueMinute is minutes after the business day starts, 0 to 1439.
	DueMinute *int    `json:"due_minute,omitzero"`
	StartsOn  *string `json:"starts_on,omitzero"`
	// EndsOn "" means no end.
	EndsOn *string `json:"ends_on,omitzero"`
}

// TaskSeriesDto is one recurring task.
type TaskSeriesDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version                int64         `json:"version"`
	SeriesID               string        `json:"series_id"`
	Title                  string        `json:"title"`
	Description            string        `json:"description,omitzero"`
	Type                   string        `json:"type"`
	Priority               string        `json:"priority"`
	AssignedToMembershipID string        `json:"assigned_to_membership_id"`
	ReviewRequired         bool          `json:"review_required"`
	ReviewerMembershipID   string        `json:"reviewer_membership_id,omitzero"`
	Recurrence             RecurrenceDto `json:"recurrence"`
	DueMinute              int           `json:"due_minute"`
	StartsOn               string        `json:"starts_on"`
	EndsOn                 string        `json:"ends_on,omitzero"`
	NextOn                 string        `json:"next_on"`
	Active                 bool          `json:"active"`
	CreatedByMembershipID  string        `json:"created_by_membership_id"`
	CreatedAt              time.Time     `json:"created_at"`
	PausedAt               time.Time     `json:"paused_at,omitzero"`
	PausedByMembershipID   string        `json:"paused_by_membership_id,omitzero"`
}

// CreateTaskSeriesResponse names the new series.
type CreateTaskSeriesResponse struct {
	SeriesID string `json:"series_id"`
}

// ListTaskSeriesResponse is one page of series.
type ListTaskSeriesResponse struct {
	Items      []TaskSeriesDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitzero"`
	Sort       string          `json:"sort"`
}

func seriesToDto(s query.SeriesView) TaskSeriesDto {
	d := s.Definition
	rec := RecurrenceDto{Kind: string(d.Recurrence.Kind), MonthDay: d.Recurrence.MonthDay}
	for _, day := range d.Recurrence.Weekdays {
		rec.Weekdays = append(rec.Weekdays, int(day))
	}
	out := TaskSeriesDto{
		SeriesID: s.ID.String(), Title: d.Title, Description: d.Description, Type: d.Type.String(),
		Priority: d.Priority.String(), AssignedToMembershipID: d.AssigneeID, ReviewRequired: d.ReviewRequired,
		ReviewerMembershipID: d.ReviewerID, Recurrence: rec, DueMinute: d.DueMinute,
		StartsOn: d.StartsOn.Format(time.DateOnly), NextOn: s.NextOn.Format(time.DateOnly), Active: s.Active,
		CreatedByMembershipID: s.CreatedBy, CreatedAt: s.CreatedAt, PausedAt: s.PausedAt,
		PausedByMembershipID: s.PausedBy, Version: s.Version,
	}
	if !d.EndsOn.IsZero() {
		out.EndsOn = d.EndsOn.Format(time.DateOnly)
	}
	return out
}
