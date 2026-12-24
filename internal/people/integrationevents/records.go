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

var (
	_ TenantScoped = WorkdayPolicyChangedV1{}
	_ TenantScoped = HolidayChangedV1{}

	_ = register(WorkdayPolicyChangedV1{})
	_ = register(HolidayChangedV1{})
)
