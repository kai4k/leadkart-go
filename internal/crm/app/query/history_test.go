package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog/calllogtest"
)

// ADR 0076 section 5.3 (A1, A2): what a person did on a lead stays visible after they leave. The
// two reads return a lead's assignment history and its call log, newest first, cursor-paginated,
// for any member including one who has left (the rows name membership ids; they are never filtered
// by who is active now). The scope check is the caller's, before these run.

func TestListAssignmentHistory_NewestFirstPagedAndKeepsLeavers(t *testing.T) {
	t.Parallel()
	repo := assignmenthistorytest.NewFakeRepository()
	leaver, mgr, rep := uuid.NewString(), uuid.NewString(), uuid.NewString()
	base := pinnedNow()
	add := func(prev, to, by, reason string, at time.Time, batch string) {
		e, err := assignmenthistory.New(assignmenthistory.ID(ids.NewV7().String()), testTenantID, leadIDA, prev, to, by, reason, at, at)
		if err != nil {
			t.Fatal(err)
		}
		if batch != "" {
			if e, err = e.InBatch(batch); err != nil {
				t.Fatal(err)
			}
		}
		if err := repo.Add(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	batch := uuid.NewString()
	add("", leaver, mgr, "first", base, "")
	add(leaver, rep, mgr, "leaver", base.Add(time.Hour), batch)
	add(rep, mgr, mgr, "cover", base.Add(2*time.Hour), "")

	h := query.NewListAssignmentHistoryHandler(repo)
	page, err := h.Handle(t.Context(), query.ListAssignmentHistoryQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || !page.HasMore || page.Items[0].Reason != "cover" || page.Items[1].Reason != "leaver" {
		t.Fatalf("first page %+v", page)
	}
	if page.Items[1].BatchID != batch || page.Items[1].PreviousAssignee != leaver || page.Items[1].AssignedBy != mgr {
		t.Fatalf("the leaver's move is not fully visible: %+v", page.Items[1])
	}
	cursor, err := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListCrmAssignmentHistory, testTenantID))
	if err != nil {
		t.Fatal(err)
	}
	rest, err := h.Handle(t.Context(), query.ListAssignmentHistoryQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 2, Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(rest.Items) != 1 || rest.HasMore || rest.Items[0].Reason != "first" || rest.Items[0].Assignee != leaver {
		t.Fatalf("second page %+v", rest)
	}
}

func TestListCallLogs_NewestFirstPaged(t *testing.T) {
	t.Parallel()
	repo := calllogtest.NewFakeRepository()
	leaver := uuid.NewString()
	base := pinnedNow()
	for i := range 3 {
		c, err := calllog.New(calllog.ID(ids.NewV7().String()), testTenantID, leadIDA, calllog.OutcomeConnected, "call", leaver, base.Add(time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Add(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	h := query.NewListCallLogsHandler(repo)
	page, err := h.Handle(t.Context(), query.ListCallLogsQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || !page.HasMore || !page.Items[0].LoggedAt.After(page.Items[1].LoggedAt) || page.Items[0].LoggedBy != leaver {
		t.Fatalf("first page %+v", page)
	}
	cursor, _ := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListCrmCallLogs, testTenantID))
	rest, err := h.Handle(t.Context(), query.ListCallLogsQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 2, Cursor: cursor})
	if err != nil || len(rest.Items) != 1 || rest.HasMore {
		t.Fatalf("second page %+v, %v", rest, err)
	}
}
