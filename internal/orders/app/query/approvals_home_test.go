package query_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
)

type noTeam struct{}

func (noTeam) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: m, Active: true}}, nil
}

type initialPolicy struct{}

func (initialPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Initial(), nil
}

// countingNames names every member and records how many it was asked for.
type countingNames struct{ asked *[]int }

func (c countingNames) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	*c.asked = append(*c.asked, len(ids))
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		out[id] = "name of " + id
	}
	return out, nil
}

// TestOldestDecidable_CountsTheWindowNamesOnlyWhatTheHomeShows (APR-I6): 40 discount and 30
// write-off requests wait; the window counts each kind up to 25 (a floor at it), the Home shows the
// two longest-waiting across both, and each kind's own oldest for "Today": names are read for those
// rows only (at most rows + one per kind), never for the whole window.
func TestOldestDecidable_CountsTheWindowNamesOnlyWhatTheHomeShows(t *testing.T) {
	t.Parallel()
	tid := tenant.ID("0197a2c0-0000-7000-8000-0000000000aa")
	repo := approvaltest.NewFakeRepository()
	start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	add := func(i int, kind approval.Kind) {
		in := approval.NewInput{
			ID: approval.ID(fmt.Sprintf("r-%03d", i)), TenantID: tid, Kind: kind,
			RequestedValue: 800, LimitAtRequest: 500,
			Requester: membership.ID(fmt.Sprintf("m-%03d", i)), RequesterRank: 50,
			Reason: "matching the distributor's rate", Now: start.Add(time.Duration(i) * time.Minute),
		}
		if kind == approval.KindDiscount {
			in.Subject = approval.Subject{QuotationID: fmt.Sprintf("q-%03d", i), RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead"}
		} else {
			in.Subject = approval.Subject{OrderID: "o", InvoiceID: fmt.Sprintf("i-%03d", i), Ref: "SO-0001", CustomerLeadID: "lead"}
			in.RequestedValue, in.LimitAtRequest = 4500, 0
		}
		r, err := approval.New(in)
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), r))
	}
	// write-offs wait longest (minutes 0..29), then the discounts (minutes 30..69)
	for i := range 30 {
		add(i, approval.KindWriteOff)
	}
	for i := 30; i < 70; i++ {
		add(i, approval.KindDiscount)
	}
	var asked []int
	reads := query.NewApprovalReads(repo, decide.New(noTeam{}, initialPolicy{}), countingNames{asked: &asked})
	ten := 10
	admin := decide.Caller{MembershipID: "admin", Rank: &ten, MayApprove: func(approval.Kind) bool { return true }}

	got, err := query.NewOldestDecidableApprovalsHandler(reads).Handle(t.Context(), query.OldestDecidableQuery{
		TenantID: tid, Caller: admin, Window: 25, Rows: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 50, got.Count, "25 of each kind read")
	require.True(t, got.Capped)
	require.Len(t, got.Oldest, 2)
	require.Equal(t, []string{"r-000", "r-001"}, []string{got.Oldest[0].ID, got.Oldest[1].ID}, "the longest-waiting across both kinds")
	require.Equal(t, "name of m-000", got.Oldest[0].RequesterName)
	require.Equal(t, "r-030", got.PerKind[approval.KindDiscount].Oldest.ID, "the discounts' own oldest, for Today")
	require.Equal(t, "name of m-030", got.PerKind[approval.KindDiscount].Oldest.RequesterName)
	require.Equal(t, "r-000", got.PerKind[approval.KindWriteOff].Oldest.ID)
	require.EqualValues(t, 25, got.PerKind[approval.KindWriteOff].Count)
	require.Equal(t, []int{3}, asked, "one name read, for the rows shown and each kind's oldest only")
}
