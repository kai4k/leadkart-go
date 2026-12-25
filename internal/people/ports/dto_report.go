package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
)

// Error codes of the daily reports, reviews and team page.
const (
	ErrCodeReportExists         = "report_exists"
	ErrCodeReportNotEditable    = "report_not_editable"
	ErrCodeReportNotSubmitted   = "report_not_submitted"
	ErrCodeReportDateOutOfRange = "report_date_out_of_range"
	ErrCodeReportsOff           = "reports_off"
	ErrCodeDailyReportNotFound  = "daily_report_not_found"
	ErrCodeCountsUnavailable    = "counts_unavailable"
	ErrCodeReviewExists         = "review_exists"
	ErrCodeReviewAcknowledged   = "review_acknowledged"
	ErrCodePeriodInFuture       = "period_in_future"
	ErrCodeReviewNotFound       = "review_not_found"
	ErrCodeReviewMemberNotFound = "member_not_found"
)

// ReportDecisionDto is one approval or return.
type ReportDecisionDto struct {
	Outcome string    `json:"outcome"`
	Comment string    `json:"comment"`
	By      string    `json:"by"`
	ByName  string    `json:"by_name"`
	At      time.Time `json:"at"`
}

// DailyReportDto is one member's report of one business day. Counts are frozen at submission and
// live before it.
type DailyReportDto struct {
	ID                string              `json:"id"`
	MembershipID      string              `json:"membership_id"`
	MemberName        string              `json:"member_name"`
	BusinessDate      string              `json:"business_date"`
	Notes             string              `json:"notes"`
	Plan              string              `json:"plan"`
	State             string              `json:"state"`
	SubmittedAt       *time.Time          `json:"submitted_at,omitzero"`
	Counts            *dailyreport.Counts `json:"counts"`
	CountsUnavailable bool                `json:"counts_unavailable,omitempty"`
	Reviews           []ReportDecisionDto `json:"reviews"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
}

// ReportTodayDto is the caller's business day.
type ReportTodayDto struct {
	BusinessDate      string              `json:"business_date"`
	ReportMode        string              `json:"report_mode"`
	DueAt             *time.Time          `json:"due_at,omitzero"`
	Report            *DailyReportDto     `json:"report"`
	Counts            *dailyreport.Counts `json:"counts"`
	CountsUnavailable bool                `json:"counts_unavailable,omitempty"`
}

// CreateReportRequest starts the caller's report of a day.
type CreateReportRequest struct {
	Date  string `json:"date"`
	Notes string `json:"notes"`
	Plan  string `json:"plan"`
}

// EditReportRequest replaces a report's text.
type EditReportRequest struct {
	Notes string `json:"notes"`
	Plan  string `json:"plan"`
}

// DecisionCommentRequest carries the comment of an approval, return or acknowledgement.
type DecisionCommentRequest struct {
	Comment string `json:"comment"`
}

// CreatedReportResponse names the new report.
type CreatedReportResponse struct {
	ID string `json:"id"`
}

// ListReportsResponse is one page of reports.
type ListReportsResponse struct {
	Items      []DailyReportDto `json:"items"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

// ReviewDto is one member's monthly review.
type ReviewDto struct {
	ID                     string     `json:"id"`
	MembershipID           string     `json:"membership_id"`
	MemberName             string     `json:"member_name"`
	Month                  string     `json:"month"`
	ReviewerMembershipID   string     `json:"reviewer_membership_id"`
	ReviewerName           string     `json:"reviewer_name"`
	Rating                 *int       `json:"rating"`
	Strengths              string     `json:"strengths"`
	Improvements           string     `json:"improvements"`
	Goals                  string     `json:"goals"`
	ManagerNote            string     `json:"manager_note,omitempty"`
	State                  string     `json:"state"`
	SharedAt               *time.Time `json:"shared_at,omitzero"`
	AmendedAt              *time.Time `json:"amended_at,omitzero"`
	AcknowledgedAt         *time.Time `json:"acknowledged_at,omitzero"`
	AcknowledgementComment string     `json:"acknowledgement_comment,omitempty"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

// ReviewContentRequest is what the reviewer writes.
type ReviewContentRequest struct {
	Rating       *int   `json:"rating"`
	Strengths    string `json:"strengths"`
	Improvements string `json:"improvements"`
	Goals        string `json:"goals"`
	ManagerNote  string `json:"manager_note"`
}

// CreateReviewRequest starts a member's review of a month.
type CreateReviewRequest struct {
	Member string `json:"member"`
	Month  string `json:"month"`
	ReviewContentRequest
}

// CreatedReviewResponse names the new review.
type CreatedReviewResponse struct {
	ID string `json:"id"`
}

// ListReviewsResponse is one page of reviews.
type ListReviewsResponse struct {
	Items      []ReviewDto `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// ReviewBoardRowDto is a member and their review of the month, if any.
type ReviewBoardRowDto struct {
	Member   RegisterMemberDto `json:"member"`
	State    string            `json:"state"`
	ReviewID string            `json:"review_id,omitempty"`
	Rating   *int              `json:"rating,omitzero"`
}

// ReviewBoardResponse is one page of a month's board.
type ReviewBoardResponse struct {
	Month      string              `json:"month"`
	Items      []ReviewBoardRowDto `json:"items"`
	HasMore    bool                `json:"has_more"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

// ReportTallyDto counts a month's reports.
type ReportTallyDto struct {
	Submitted int `json:"submitted"`
	Approved  int `json:"approved"`
	Returned  int `json:"returned"`
	Missing   int `json:"missing"`
}

// ReviewMonthSummaryDto is the figures a review is written from.
type ReviewMonthSummaryDto struct {
	Month             string              `json:"month"`
	Attendance        MonthTotalsDto      `json:"attendance"`
	Reports           ReportTallyDto      `json:"reports"`
	Counts            *dailyreport.Counts `json:"counts"`
	CountsUnavailable bool                `json:"counts_unavailable,omitempty"`
}

// TeamSummaryDto counts the team by status and what waits for the caller.
type TeamSummaryDto struct {
	Working             int   `json:"working"`
	NotStarted          int   `json:"not_started"`
	OnLeave             int   `json:"on_leave"`
	Late                int   `json:"late"`
	Absent              int   `json:"absent"`
	ReportsToReview     int64 `json:"reports_to_review"`
	LeaveToDecide       int64 `json:"leave_to_decide"`
	CorrectionsToDecide int64 `json:"corrections_to_decide"`
	TasksToReview       int64 `json:"tasks_to_review"`
}

// TeamTasksDto is a member's task figures.
type TeamTasksDto struct {
	Open     int `json:"open"`
	Overdue  int `json:"overdue"`
	InReview int `json:"in_review"`
}

// TeamRowDto is one member's day.
type TeamRowDto struct {
	Member        RegisterMemberDto   `json:"member"`
	Status        string              `json:"status"`
	StartedAt     *time.Time          `json:"started_at,omitzero"`
	EndedAt       *time.Time          `json:"ended_at,omitzero"`
	WorkedMinutes int                 `json:"worked_minutes"`
	ReportState   string              `json:"report_state,omitempty"`
	Counts        *dailyreport.Counts `json:"counts"`
	Tasks         TeamTasksDto        `json:"tasks"`
}

// TeamTodayResponse is one page of a team's day.
type TeamTodayResponse struct {
	Date              string         `json:"date"`
	Summary           TeamSummaryDto `json:"summary"`
	Items             []TeamRowDto   `json:"items"`
	HasMore           bool           `json:"has_more"`
	NextCursor        string         `json:"next_cursor,omitempty"`
	CountsUnavailable bool           `json:"counts_unavailable,omitempty"`
}
