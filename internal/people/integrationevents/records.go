package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// WorkdayPolicyChangedV1 says a company's workday rules moved to a new version.
type WorkdayPolicyChangedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Version       int64     `json:"version"`
	ChangedKeys   []string  `json:"changed_keys"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (WorkdayPolicyChangedV1) Topic() string { return "people.workday_policy_changed.v1" }

// OccurredAt is when it happened.
func (e WorkdayPolicyChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e WorkdayPolicyChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// HolidayChangedV1 says a holiday was added, renamed, deactivated or reactivated.
type HolidayChangedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	HolidayID     uuid.UUID `json:"holiday_id"`
	OnDate        string    `json:"on_date"`
	Change        string    `json:"change"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (HolidayChangedV1) Topic() string { return "people.holiday_changed.v1" }

// OccurredAt is when it happened.
func (e HolidayChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e HolidayChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// DayStartedV1 says a member started their business day.
type DayStartedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	DayID         uuid.UUID `json:"day_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	BusinessDate  string    `json:"business_date"`
	StartedAt     time.Time `json:"started_at"`
	Late          bool      `json:"late"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (DayStartedV1) Topic() string { return "people.day_started.v1" }

// OccurredAt is when it happened.
func (e DayStartedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e DayStartedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// DayEndedV1 says a member ended their business day.
type DayEndedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	DayID         uuid.UUID `json:"day_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	BusinessDate  string    `json:"business_date"`
	StartedAt     time.Time `json:"started_at"`
	EndedAt       time.Time `json:"ended_at"`
	WorkedMinutes int       `json:"worked_minutes"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (DayEndedV1) Topic() string { return "people.day_ended.v1" }

// OccurredAt is when it happened.
func (e DayEndedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e DayEndedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// AttendanceCorrectionRequestedV1 says a member asked for one day's times to be corrected.
type AttendanceCorrectionRequestedV1 struct {
	TenantIDClaim       uuid.UUID  `json:"tenant_id"`
	CorrectionID        uuid.UUID  `json:"correction_id"`
	MembershipID        uuid.UUID  `json:"membership_id"`
	BusinessDate        string     `json:"business_date"`
	ManagerMembershipID *uuid.UUID `json:"manager_membership_id,omitzero"`
	OccurredAtUTC       time.Time  `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (AttendanceCorrectionRequestedV1) Topic() string {
	return "people.attendance_correction_requested.v1"
}

// OccurredAt is when it happened.
func (e AttendanceCorrectionRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e AttendanceCorrectionRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// AttendanceCorrectionApprovedV1 says a correction was approved.
type AttendanceCorrectionApprovedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	CorrectionID  uuid.UUID `json:"correction_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	BusinessDate  string    `json:"business_date"`
	DecidedBy     uuid.UUID `json:"decided_by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (AttendanceCorrectionApprovedV1) Topic() string {
	return "people.attendance_correction_approved.v1"
}

// OccurredAt is when it happened.
func (e AttendanceCorrectionApprovedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e AttendanceCorrectionApprovedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// AttendanceCorrectionRejectedV1 says a correction was rejected.
type AttendanceCorrectionRejectedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	CorrectionID  uuid.UUID `json:"correction_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	BusinessDate  string    `json:"business_date"`
	DecidedBy     uuid.UUID `json:"decided_by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (AttendanceCorrectionRejectedV1) Topic() string {
	return "people.attendance_correction_rejected.v1"
}

// OccurredAt is when it happened.
func (e AttendanceCorrectionRejectedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e AttendanceCorrectionRejectedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = DayStartedV1{}
	_ TenantScoped = LeaveTypeChangedV1{}
	_ TenantScoped = LeaveRequestedV1{}
	_ TenantScoped = LeaveApprovedV1{}
	_ TenantScoped = LeaveRejectedV1{}
	_ TenantScoped = LeaveCancelledV1{}
	_ TenantScoped = LeaveAdjustedV1{}
	_ TenantScoped = LeaveGrantedV1{}
	_ TenantScoped = DayEndedV1{}
	_ TenantScoped = WorkdayPolicyChangedV1{}
	_ TenantScoped = HolidayChangedV1{}
	_ TenantScoped = AttendanceCorrectionRequestedV1{}
	_ TenantScoped = AttendanceCorrectionApprovedV1{}
	_ TenantScoped = AttendanceCorrectionRejectedV1{}

	_ = register(DayStartedV1{})
	_ = register(DayEndedV1{})
	_ = register(WorkdayPolicyChangedV1{})
	_ = register(HolidayChangedV1{})
	_ = register(AttendanceCorrectionRequestedV1{})
	_ = register(AttendanceCorrectionApprovedV1{})
	_ = register(AttendanceCorrectionRejectedV1{})
	_ = register(LeaveTypeChangedV1{})
	_ = register(LeaveRequestedV1{})
	_ = register(LeaveApprovedV1{})
	_ = register(LeaveRejectedV1{})
	_ = register(LeaveCancelledV1{})
	_ = register(LeaveAdjustedV1{})
	_ = register(LeaveGrantedV1{})
)
