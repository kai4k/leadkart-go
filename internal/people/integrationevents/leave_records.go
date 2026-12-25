package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// LeaveTypeChangedV1 says a leave type was added, edited, deactivated or reactivated.
type LeaveTypeChangedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	LeaveTypeID   uuid.UUID `json:"leave_type_id"`
	Change        string    `json:"change"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (LeaveTypeChangedV1) Topic() string { return "people.leave_type_changed.v1" }

// OccurredAt is when it happened.
func (e LeaveTypeChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e LeaveTypeChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeaveFact is what every leave request event carries.
type LeaveFact struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	LeaveRequestID uuid.UUID `json:"leave_request_id"`
	MembershipID   uuid.UUID `json:"membership_id"`
	LeaveTypeID    uuid.UUID `json:"leave_type_id"`
	FromDate       string    `json:"from_date"`
	ToDate         string    `json:"to_date"`
	HalfDays       int       `json:"half_days"`
	// ManagerMembershipID is the member's manager when they applied; absent when they had none.
	ManagerMembershipID *uuid.UUID `json:"manager_membership_id,omitzero"`
	OccurredAtUTC       time.Time  `json:"occurred_at_utc"`
}

// OccurredAt is when it happened.
func (e LeaveFact) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e LeaveFact) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeaveRequestedV1 says a member asked for leave.
type LeaveRequestedV1 struct{ LeaveFact }

// Topic is the wire alias.
func (LeaveRequestedV1) Topic() string { return "people.leave_requested.v1" }

// LeaveApprovedV1 says leave was granted.
type LeaveApprovedV1 struct{ LeaveFact }

// Topic is the wire alias.
func (LeaveApprovedV1) Topic() string { return "people.leave_approved.v1" }

// LeaveRejectedV1 says leave was refused.
type LeaveRejectedV1 struct {
	LeaveFact
	Reason string `json:"reason"`
}

// Topic is the wire alias.
func (LeaveRejectedV1) Topic() string { return "people.leave_rejected.v1" }

// LeaveCancelledV1 says leave was withdrawn.
type LeaveCancelledV1 struct {
	LeaveFact
	WasApproved bool   `json:"was_approved"`
	Reason      string `json:"reason,omitempty"`
}

// Topic is the wire alias.
func (LeaveCancelledV1) Topic() string { return "people.leave_cancelled.v1" }

// LeaveAdjustedV1 says a balance was moved by hand.
type LeaveAdjustedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	MembershipID   uuid.UUID `json:"membership_id"`
	LeaveTypeID    uuid.UUID `json:"leave_type_id"`
	Year           int       `json:"year"`
	HalfDays       int       `json:"half_days"`
	Reason         string    `json:"reason"`
	ByMembershipID uuid.UUID `json:"by_membership_id"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (LeaveAdjustedV1) Topic() string { return "people.leave_adjusted.v1" }

// OccurredAt is when it happened.
func (e LeaveAdjustedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e LeaveAdjustedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeaveGrantedV1 says a yearly grant or a carry forward was booked.
type LeaveGrantedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	LeaveTypeID   uuid.UUID `json:"leave_type_id"`
	Year          int       `json:"year"`
	Kind          string    `json:"kind"`
	HalfDays      int       `json:"half_days"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (LeaveGrantedV1) Topic() string { return "people.leave_granted.v1" }

// OccurredAt is when it happened.
func (e LeaveGrantedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e LeaveGrantedV1) TenantID() uuid.UUID { return e.TenantIDClaim }
