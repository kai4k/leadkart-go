package bridges

import (
	"testing"

	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// The Home's caller reaches Orders' decide rule as the kinds it may approve, and a kind the Home does
// not know is approved by nobody (never read as a write-off).
func TestApprovalCaller_ApprovesOnlyTheKindsTheHomeKnows(t *testing.T) {
	t.Parallel()
	rank := 20
	got := approvalCaller(homequery.Caller{MembershipID: "m", Rank: &rank, MayApproveDiscount: true})
	if got.MembershipID != "m" || got.Rank == nil || *got.Rank != 20 {
		t.Fatalf("caller = %+v", got)
	}
	for kind, want := range map[approval.Kind]bool{approval.KindDiscount: true, approval.KindWriteOff: false, approval.Kind("refund"): false} {
		if got.Permitted(kind) != want {
			t.Errorf("Permitted(%q) = %v, want %v", kind, !want, want)
		}
	}
	wo := approvalCaller(homequery.Caller{MayApproveWriteOff: true})
	if !wo.Permitted(approval.KindWriteOff) || wo.Permitted(approval.KindDiscount) || wo.Permitted("refund") {
		t.Errorf("write-off-only caller permits the wrong kinds")
	}
}
