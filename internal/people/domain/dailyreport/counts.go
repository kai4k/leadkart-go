package dailyreport

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Counts is one member's activity over a range of business days. It is stored as a submitted
// report's snapshot and answered on the wire in the same shape.
type Counts struct {
	Calls                int64 `json:"calls"`
	CallsConnected       int64 `json:"calls_connected"`
	LeadsTouched         int64 `json:"leads_touched"`
	LeadsConverted       int64 `json:"leads_converted"`
	FollowUpsDue         int64 `json:"follow_ups_due"`
	FollowUpsOnTime      int64 `json:"follow_ups_on_time"`
	FollowUpsLate        int64 `json:"follow_ups_late"`
	FollowUpsMissed      int64 `json:"follow_ups_missed"`
	OpenOverdueFollowUps int64 `json:"open_overdue_follow_ups"`
	Quotations           int64 `json:"quotations"`
	Orders               int64 `json:"orders"`
	OrdersPaise          int64 `json:"orders_paise"`
	CollectedPaise       int64 `json:"collected_paise"`
	TasksCompleted       int64 `json:"tasks_completed"`
}

// CountsReader answers every asked member, zeros included; from and to are dates, both inclusive.
type CountsReader interface {
	Range(ctx context.Context, tenantID tenancy.ID, members []string, from, to, asOf time.Time) (map[string]Counts, error)
}
