package query_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

func historyFixture(t *testing.T) (query.GetReportingHistoryHandler, *membershiptest.FakeReportingHistory) {
	t.Helper()
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), newMembership(t, testMembershipID, testPersonID, testTenantID)); err != nil {
		t.Fatalf("add member: %v", err)
	}
	hist := membershiptest.NewFakeReportingHistory()
	return query.NewGetReportingHistoryHandler(mems, hist), hist
}

func TestGetReportingHistory_UnknownMemberIsNotFound(t *testing.T) {
	t.Parallel()
	h, _ := historyFixture(t)
	_, err := h.Handle(t.Context(), query.GetReportingHistoryQuery{TenantID: testTenantID, MembershipID: memberid.ID("99999999-9999-9999-9999-999999999999")})
	if !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("err = %v, want membership.ErrNotFound", err)
	}
}

// Newest first; a row written by platform staff shows that support acted and nothing of who.
func TestGetReportingHistory_NewestFirstAndSupportIsAnonymous(t *testing.T) {
	t.Parallel()
	h, hist := historyFixture(t)
	mgr1, mgr2 := memberid.ID("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"), memberid.ID("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb")
	if err := hist.Append(t.Context(),
		membership.ReportingChange{TenantID: testTenantID, MembershipID: testMembershipID, ManagerID: mgr1, ChangedBy: testApproverID, Reason: "joined", ChangedAt: testNow},
		membership.ReportingChange{TenantID: testTenantID, MembershipID: testMembershipID, PreviousManagerID: mgr1, ManagerID: mgr2, OperatorPersonID: person.ID("cccccccc-cccc-cccc-cccc-cccccccccccc"), BatchID: "batch-1", ChangedAt: testNow.Add(time.Hour)},
	); err != nil {
		t.Fatal(err)
	}
	page, err := h.Handle(t.Context(), query.GetReportingHistoryQuery{TenantID: testTenantID, MembershipID: testMembershipID})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 2 || page.HasMore {
		t.Fatalf("items = %+v hasMore=%v, want 2 rows", page.Items, page.HasMore)
	}
	staff, first := page.Items[0], page.Items[1]
	if !staff.BySupport || staff.ChangedBy != "" || staff.PreviousManagerID != string(mgr1) || staff.ManagerID != string(mgr2) || staff.BatchID != "batch-1" {
		t.Errorf("staff row = %+v, want support, no member, %s -> %s", staff, mgr1, mgr2)
	}
	if first.BySupport || first.ChangedBy != string(testApproverID) || first.PreviousManagerID != "" || first.Reason != "joined" || !first.ChangedAt.Equal(testNow) {
		t.Errorf("first row = %+v", first)
	}
}

func TestGetReportingHistory_KeysetPages(t *testing.T) {
	t.Parallel()
	h, hist := historyFixture(t)
	for i := range 3 {
		if err := hist.Append(t.Context(), membership.ReportingChange{TenantID: testTenantID, MembershipID: testMembershipID, Reason: string(rune('a' + i)), ChangedAt: testNow.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	p1, err := h.Handle(t.Context(), query.GetReportingHistoryQuery{TenantID: testTenantID, MembershipID: testMembershipID, PageSize: 2})
	if err != nil || len(p1.Items) != 2 || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("page 1 = %+v err=%v, want 2 rows and a next cursor", p1, err)
	}
	cur, err := pagination.Decode(p1.NextCursor, pagination.BindTenant(pagination.ListIdentityReportingHistory, testTenantID))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	p2, err := h.Handle(t.Context(), query.GetReportingHistoryQuery{TenantID: testTenantID, MembershipID: testMembershipID, PageSize: 2, Cursor: cur})
	if err != nil || len(p2.Items) != 1 || p2.HasMore || p2.Items[0].Reason != "a" {
		t.Fatalf("page 2 = %+v err=%v, want the oldest row", p2, err)
	}
}
