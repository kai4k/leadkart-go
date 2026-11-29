package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

type fakeResults struct {
	kinds map[string]bool
	view  *query.HandoverView
}

func (f *fakeResults) InsertResult(_ context.Context, r command.HandoverResult) (bool, error) {
	if f.kinds[r.Kind] {
		return false, nil
	}
	f.kinds[r.Kind] = true
	f.view.Results = append(f.view.Results, query.HandoverResultView{Kind: r.Kind, Target: r.Target, Chosen: r.Chosen, Assigned: r.Assigned, Remaining: r.Remaining})
	return true, nil
}

func (f *fakeResults) Insert(context.Context, command.HandoverRecord) error { return nil }

func (f *fakeResults) InsertRetry(context.Context, command.HandoverRetry) error { return nil }

func (f *fakeResults) Latest(context.Context, tenant.ID, membership.ID) (*query.HandoverView, error) {
	return f.view, nil
}

type fakeNames struct{}

func (fakeNames) NamesOf(_ context.Context, _ tenant.ID, ids []membership.ID) ([]query.MemberName, error) {
	return []query.MemberName{{ID: ids[0].String(), DisplayName: "Ravi Sharma"}}, nil
}

type recordedEvents struct{ got []integrationevents.Event }

func (r *recordedEvents) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	r.got = append(r.got, evs...)
	return nil
}

type inlineUoW struct{}

func (inlineUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

// ADR 0077: the call that stores the LAST kind's result emits the completion event, once, with
// everything the digests tell; the first kind, and a redelivery, emit nothing.
func TestHandoverResults_TheLastKindCompletesTheHandoverOnce(t *testing.T) {
	t.Parallel()
	tid, leaver, admin, lead, receiver, report, handover := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	store := &fakeResults{kinds: map[string]bool{}, view: &query.HandoverView{
		ID: handover.String(), RequestedBy: membership.ID(admin.String()), Lead: membership.ID(lead.String()),
		ReportsTo: membership.ID(lead.String()), MovedReports: []membership.ID{membership.ID(report.String())}, RequestsWaiting: 3,
	}}
	out := &recordedEvents{}
	h := subscribers.NewHandoverResults(store, store, fakeNames{}, out, inlineUoW{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	leads := &crmevents.CrmLeadsHandedOverV1{HandoverID: handover, TenantIDClaim: tid, FromMembershipID: leaver, TargetMembershipID: receiver, Chosen: "auto", Assigned: 12, OccurredAtUTC: at}
	tasks := &tasksevents.WorkItemsHandedOverV1{HandoverID: handover, TenantIDClaim: tid, FromMembershipID: leaver, Chosen: "fallback", Remaining: 2, OccurredAtUTC: at}

	if err := h.HandleLeads(t.Context(), leads); err != nil || len(out.got) != 0 {
		t.Fatalf("the first kind: %v, %d events, want none", err, len(out.got))
	}
	if err := h.HandleTasks(t.Context(), tasks); err != nil || len(out.got) != 1 {
		t.Fatalf("the last kind: %v, %d events, want one", err, len(out.got))
	}
	ev, ok := out.got[0].(integrationevents.MemberHandoverCompletedV1)
	if !ok || ev.HandoverID != handover || ev.MembershipID != leaver || ev.MemberName != "Ravi Sharma" || ev.RequestedBy != admin ||
		ev.LeadMembershipID != lead || len(ev.MovedReports) != 1 || ev.MovedReports[0] != report || ev.RequestsWaiting != 3 {
		t.Fatalf("event: %+v", out.got[0])
	}
	if len(ev.Work) != 2 || ev.Work[0].Kind != "leads" || ev.Work[0].TargetMembershipID != receiver || ev.Work[0].Assigned != 12 || ev.Work[1].Kind != "tasks" || ev.Work[1].Remaining != 2 {
		t.Fatalf("work: %+v", ev.Work)
	}
	if err := h.HandleTasks(t.Context(), tasks); err != nil || len(out.got) != 1 {
		t.Fatalf("a redelivery: %v, %d events, want still one", err, len(out.got))
	}
}
