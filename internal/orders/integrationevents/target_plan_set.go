package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// TargetPlanSetV1 signals a member's sales target for a month was set or changed (a new value,
// a clearing, or new product lines). TenantScoped: Notifications tells the member
// ("Your December target: ₹6.5L"). Drain-mapped from the plan's domain event.
type TargetPlanSetV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	PlanID        string    `json:"plan_id"`
	MembershipID  string    `json:"membership_id"`
	// Period is the month, YYYY-MM.
	Period string `json:"period"`
	// ValuePaise is the money target; null when it was cleared (or only product lines are set).
	ValuePaise *int64 `json:"value_paise"`
	// PreviousValuePaise is the money target before the change (null when there was none):
	// equal to ValuePaise when only the product lines changed.
	PreviousValuePaise *int64 `json:"previous_value_paise"`
	// MemberActive is whether the member still works for the company.
	MemberActive bool `json:"member_active"`
	Version      int  `json:"version"`
	// ChangedByMembershipID is empty when platform staff made the change.
	ChangedByMembershipID string    `json:"changed_by_membership_id"`
	SetAtUTC              time.Time `json:"set_at_utc"`
}

// TopicTargetPlanSetV1 is the canonical wire alias.
const TopicTargetPlanSetV1 = "orders.target_plan_set.v1"

// Topic returns the canonical wire alias.
func (TargetPlanSetV1) Topic() string { return TopicTargetPlanSetV1 }

// OccurredAt returns the domain timestamp.
func (e TargetPlanSetV1) OccurredAt() time.Time { return e.SetAtUTC }

// TenantID satisfies [TenantScoped].
func (e TargetPlanSetV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = TargetPlanSetV1{}
	_              = register(TargetPlanSetV1{})
)
