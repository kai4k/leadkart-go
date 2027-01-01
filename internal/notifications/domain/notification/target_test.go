package notification_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// INB-C2: every notification Go writes names its record as {kind, id}; the dedup suffix of a source
// key never reaches the web, and a page-only notice (team, permission requests) carries no id.
func TestTargetOf(t *testing.T) {
	t.Parallel()
	const id = "0190a000-0000-7000-8000-0000000000a1"
	for name, tc := range map[string]struct {
		typ, sourceID string
		want          notification.Target
		ok            bool
	}{
		"lead":                         {"lead", id, notification.Target{Kind: "lead", ID: id}, true},
		"stock below reorder, dated":   {"product_reorder", id + ":2026-11-30", notification.Target{Kind: "product", ID: id}, true},
		"batch expiry tier":            {"batch_expiry_tier", id + ":90", notification.Target{Kind: "batch", ID: id}, true},
		"batch expired":                {"batch_expired", id, notification.Target{Kind: "batch", ID: id}, true},
		"invoice overdue":              {"invoice_overdue", id + ":2026-11-30", notification.Target{Kind: "invoice", ID: id}, true},
		"cheque bounced":               {"cheque_bounced", id, notification.Target{Kind: "cheque", ID: id}, true},
		"purchase order overdue":       {"purchase_order_overdue", id + ":2026-11-30", notification.Target{Kind: "purchase_order", ID: id}, true},
		"purchase bill due":            {"purchase_bill_due", id + ":2026-11-30", notification.Target{Kind: "purchase_bill", ID: id}, true},
		"job work return due":          {"purchase_job_work_return_due", id + ":2026-11-30", notification.Target{Kind: "job_work_challan", ID: id}, true},
		"approval":                     {"approval_request", id, notification.Target{Kind: "approval_request", ID: id}, true},
		"order":                        {"order", id, notification.Target{Kind: "order", ID: id}, true},
		"work item":                    {"work_item", id, notification.Target{Kind: "work_item", ID: id}, true},
		"assigned batch of leads":      {"lead_batch", id, notification.Target{Kind: "lead_batch", ID: id}, true},
		"handed-over leads":            {"member_handover_receiver_leads", id, notification.Target{Kind: "lead_handover", ID: id}, true},
		"handed-over tasks: a page":    {"member_handover_receiver_tasks", id, notification.Target{Kind: "tasks"}, true},
		"handover admin: no member id": {"member_handover_admin", id, notification.Target{Kind: "team"}, true},
		"new manager: no member id":    {"member_handover_report", id, notification.Target{Kind: "team"}, true},
		"approver":                     {"member_handover_approver", id, notification.Target{Kind: "permission_requests"}, true},
		"opening payable due, dated":   {"purchase_opening_payable_due", id + ":2026-11-30", notification.Target{Kind: "opening_payable", ID: id}, true},
		"target set: the month page":   {"target_plan", id + "@3", notification.Target{Kind: "targets"}, true},
		"an id that is not a uuid":     {"order", "SO-1", notification.Target{Kind: "order"}, true},
		"saved search match":           {"marketplace_lead", id, notification.Target{Kind: "marketplace_lead", ID: id}, true},
		"a manual notice":              {"", "", notification.Target{}, false},
		"an unknown source":            {"something_new", id, notification.Target{}, false},
	} {
		got, ok := notification.TargetOf(tc.typ, tc.sourceID)
		require.Equal(t, tc.ok, ok, name)
		require.Equal(t, tc.want, got, name)
		if ok {
			require.Contains(t, notification.TargetKinds(), got.Kind, name)
		}
	}
}
