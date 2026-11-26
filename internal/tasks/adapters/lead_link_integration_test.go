//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ADR 0076 W7 and L6 against a real database: a task keeps its lead link, the move of a reassigned
// lead's open tasks and the bulk transfer of a leaver's tasks read and write through the real
// repository (the lead and open-only list filters, the per-task transaction, the by-state count).
func TestWorkItems_LeadLinkMoveBulkAndCounts(t *testing.T) {
	pool := sharedPG.Pool()
	ctx := t.Context()
	repo := adapters.NewWorkItemRepository(pool, pg.NewTransactor(pool))
	owner := adapters.NewLeadOwnershipPG(pool, pg.NewTransactor(pool))
	history := adapters.NewAssignmentHistoryPG(pool, pg.NewTransactor(pool))
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	tid := tenant.ID(uuid.NewString())
	leaver, to, by := uuid.NewString(), uuid.NewString(), uuid.NewString()
	lead, otherLead := uuid.NewString(), uuid.NewString()

	add := func(assignee, leadID string, finish bool) workitem.ID {
		t.Helper()
		id := workitem.ID(uuid.NewString())
		w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
			ID: id, TenantID: tid, Type: workitem.TypeCallbackReminder, Title: "Callback",
			AssignedToMembershipID: assignee, AssignedByMembershipID: assignee, CreatedByMembershipID: assignee,
			DueAt: now.Add(time.Hour), Now: now, LeadID: leadID,
			Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: uuid.NewString()},
		})
		if err != nil {
			t.Fatal(err)
		}
		if finish {
			if err := w.Start(assignee, now); err != nil {
				t.Fatal(err)
			}
			if err := w.Complete(assignee, now); err != nil {
				t.Fatal(err)
			}
		}
		if err := repo.Add(ctx, w); err != nil {
			t.Fatal(err)
		}
		return id
	}
	assigneeOf := func(id workitem.ID) string {
		t.Helper()
		w, err := repo.GetByID(ctx, tid, id)
		if err != nil {
			t.Fatal(err)
		}
		return w.AssignedToMembershipID()
	}

	pending, finished, elsewhere := add(leaver, lead, false), add(leaver, lead, true), add(leaver, otherLead, false)

	// the lead link round-trips, and the lead and open-only filters select by it
	if w, err := repo.GetByID(ctx, tid, pending); err != nil || w.LeadID() != lead {
		t.Fatalf("lead link after a round trip: %q, %v", w.LeadID(), err)
	}
	page, err := repo.ListPage(ctx, tid, workitem.ListFilter{LeadID: lead, OpenOnly: true}, pagination.Cursor{}, 50)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID() != pending {
		t.Fatalf("open tasks of the lead: %d items, %v; want only the pending one", len(page.Items), err)
	}

	// W7: the lead moves, its open task follows, the finished one and the other lead's stay
	out, err := command.NewMoveLeadWorkItemsHandler(repo, owner, clock).Handle(ctx, command.MoveLeadWorkItemsCommand{
		TenantID: tid, LeadID: lead, From: leaver, To: to, By: by, Reason: "leaver",
	})
	if err != nil || out.Moved != 1 {
		t.Fatalf("move = %+v, %v; want 1 moved", out, err)
	}
	if assigneeOf(pending) != to || assigneeOf(finished) != leaver || assigneeOf(elsewhere) != leaver {
		t.Errorf("assignees after the move: pending %s finished %s elsewhere %s", assigneeOf(pending), assigneeOf(finished), assigneeOf(elsewhere))
	}

	// I-3: the move left a durable, readable row in the same transaction: who, from whom, to whom, why
	rows, err := history.ListByWorkItem(ctx, tid, pending, pagination.Cursor{}, 50)
	if err != nil || len(rows.Items) != 1 || rows.Items[0].PreviousAssignee != leaver || rows.Items[0].Assignee != to ||
		rows.Items[0].AssignedBy != by || rows.Items[0].Reason != "leaver" {
		t.Fatalf("history of the moved task = %+v, %v; want one row leaver -> to by %s for \"leaver\"", rows.Items, err, by)
	}

	// I-7: an older lead-assigned event, replayed after a newer one, never moves a task backwards:
	// the watermark answers with the newer holder
	newer, err := owner.Advance(ctx, tid, uuid.NewString(), to, now.Add(time.Hour))
	if err != nil || newer != to {
		t.Fatalf("first advance = %q, %v", newer, err)
	}
	staleLead := uuid.NewString()
	if cur, err := owner.Advance(ctx, tid, staleLead, by, now.Add(2*time.Minute)); err != nil || cur != by {
		t.Fatalf("advance = %q, %v, want the event's own holder", cur, err)
	}
	if cur, err := owner.Advance(ctx, tid, staleLead, leaver, now); err != nil || cur != by {
		t.Fatalf("stale advance = %q, %v, want the newer holder %s", cur, err, by)
	}

	// the by-state count is what the handover summary reads: the leaver now holds one open task
	counts, err := repo.CountOpenByState(ctx, tid, leaver)
	if err != nil || counts != (workitem.OpenCounts{Pending: 1}) {
		t.Fatalf("open counts = %+v, %v; want one pending", counts, err)
	}

	// L6: the bulk transfer of everything the leaver still holds, in a batch the events carry
	bulk := command.NewBulkReassignWorkItemsHandler(
		command.NewReassignWorkItemHandler(repo, noSubordinates{}, anyMember{}, clock), repo, uuid.NewString)
	res, err := bulk.Handle(ctx, command.BulkReassignWorkItemsCommand{
		TenantID: tid, ToAssignee: to, ActedBy: by, Reason: "left", FromAssignee: leaver, AnyActiveMember: true,
	})
	if err != nil || res.Assigned != 1 || res.Remaining != 0 || assigneeOf(elsewhere) != to {
		t.Fatalf("bulk = %+v, %v; the leaver's last open task should move", res, err)
	}
	if _, err := bulk.Handle(ctx, command.BulkReassignWorkItemsCommand{TenantID: tid, ToAssignee: to, ActedBy: by, Reason: "x", AnyActiveMember: true}); !errors.Is(err, bulktransfer.ErrSelection) {
		t.Errorf("a call naming neither ids nor a source member: %v, want ErrSelection", err)
	}
}

// noSubordinates and anyMember stand in for the composition root's adapters (the identity schema is
// not part of this package's fixture): the all-scope bulk call asks only whether the target is active.
type noSubordinates struct{}

func (noSubordinates) ListSubordinateMembershipIDs(context.Context, tenant.ID, string) ([]string, error) {
	return nil, nil
}

type anyMember struct{}

func (anyMember) ExistsActiveInTenant(context.Context, tenant.ID, string) (bool, error) {
	return true, nil
}
