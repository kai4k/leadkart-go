package workitem_test

import (
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

// fixedNow is the deterministic instant test fixtures pass to domain
// factories per the clock-injection refactor + Khorikov §8 (tests
// pin time; never derive from a wall-clock call).
var fixedNow = time.Date(2026, 5, 26, 10, 0, 0, 0, time.UTC)

// newID returns a fresh UUIDv4 string for use as a workitem.ID /
// membership ID in tests. UUIDv7 is for production B-tree locality;
// v4 is fine for test pinning.
func newID(t *testing.T) string {
	t.Helper()
	return uuid.New().String()
}

func sampleParams(t *testing.T, now time.Time) workitem.NewParams {
	t.Helper()
	return workitem.NewParams{
		ID:                     workitem.ID(newID(t)),
		TenantID:               tenancy.ID(newID(t)),
		Type:                   workitem.TypeManual,
		Priority:               workitem.PriorityMedium,
		Title:                  "Follow up with Pharma X",
		Description:            "Quoted yesterday, expect a reply today.",
		AssignedToMembershipID: newID(t),
		AssignedByMembershipID: newID(t),
		CreatedByMembershipID:  newID(t),
		DueAt:                  now.Add(2 * time.Hour),
		Now:                    now,
	}
}

func TestNewManual_Valid(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w, err := workitem.NewManual(sampleParams(t, now))
	require.NoError(t, err)
	require.Equal(t, workitem.StatePending, w.State())
	require.Equal(t, workitem.TypeManual, w.Type())
	require.Equal(t, workitem.PriorityMedium, w.Priority())

	evs := w.PullEvents()
	require.Len(t, evs, 1)
	created, ok := evs[0].(workitem.CreatedEvent)
	require.True(t, ok)
	require.Equal(t, w.ID(), created.WorkItemID)
	require.Equal(t, workitem.TypeManual, created.Type)
	require.Empty(t, created.SourceModule)
}

func TestNewManual_DefaultsPriorityWhenEmpty(t *testing.T) {
	t.Parallel()
	now := fixedNow
	p := sampleParams(t, now)
	p.Priority = ""
	w, err := workitem.NewManual(p)
	require.NoError(t, err)
	require.Equal(t, workitem.PriorityMedium, w.Priority())
}

func TestNewManual_RejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	now := fixedNow
	cases := []struct {
		name  string
		mut   func(p *workitem.NewParams)
		match string
	}{
		{"empty id", func(p *workitem.NewParams) { p.ID = "" }, "id"},
		{"bad uuid id", func(p *workitem.NewParams) { p.ID = "not-a-uuid" }, "id"},
		{"empty tenant", func(p *workitem.NewParams) { p.TenantID = "" }, "tenant"},
		{"empty assignee", func(p *workitem.NewParams) { p.AssignedToMembershipID = "" }, "assigned_to"},
		{"bad uuid assignee", func(p *workitem.NewParams) { p.AssignedToMembershipID = "x" }, "assigned_to"},
		{"empty assigner", func(p *workitem.NewParams) { p.AssignedByMembershipID = "" }, "assigned_by"},
		{"empty creator", func(p *workitem.NewParams) { p.CreatedByMembershipID = "" }, "created_by"},
		{"empty title", func(p *workitem.NewParams) { p.Title = "  " }, "title"},
		{"oversize title", func(p *workitem.NewParams) { p.Title = strings.Repeat("a", 201) }, "title"},
		{"oversize description", func(p *workitem.NewParams) { p.Description = strings.Repeat("a", 4001) }, "description"},
		{"bad type", func(p *workitem.NewParams) { p.Type = "weird" }, "type"},
		{"bad priority", func(p *workitem.NewParams) { p.Priority = "epic" }, "priority"},
		{"zero due_at", func(p *workitem.NewParams) { p.DueAt = time.Time{} }, "due_at"},
		{"zero now", func(p *workitem.NewParams) { p.Now = time.Time{} }, "now"},
		{"bad batch id", func(p *workitem.NewParams) { p.BatchID = "not-uuid" }, "batch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := sampleParams(t, now)
			tc.mut(&p)
			_, err := workitem.NewManual(p)
			require.Error(t, err)
			require.ErrorIs(t, err, workitem.ErrInvalid)
			require.Contains(t, err.Error(), tc.match)
		})
	}
}

func TestNewAutoCreated_RequiresSource(t *testing.T) {
	t.Parallel()
	now := fixedNow
	p := workitem.AutoCreateParams{
		ID:                     workitem.ID(newID(t)),
		TenantID:               tenancy.ID(newID(t)),
		Type:                   workitem.TypeFollowUp,
		Priority:               workitem.PriorityHigh,
		Title:                  "Callback: Pharma Y",
		AssignedToMembershipID: newID(t),
		AssignedByMembershipID: newID(t),
		CreatedByMembershipID:  newID(t),
		DueAt:                  now.Add(time.Hour),
		Now:                    now,
		// Source intentionally empty
	}
	_, err := workitem.NewAutoCreated(p)
	require.ErrorIs(t, err, workitem.ErrInvalid)
}

func TestNewAutoCreated_Valid(t *testing.T) {
	t.Parallel()
	now := fixedNow
	p := workitem.AutoCreateParams{
		ID:                     workitem.ID(newID(t)),
		TenantID:               tenancy.ID(newID(t)),
		Type:                   workitem.TypeFollowUp,
		Priority:               workitem.PriorityHigh,
		Title:                  "Callback: Pharma Y",
		AssignedToMembershipID: newID(t),
		AssignedByMembershipID: newID(t),
		CreatedByMembershipID:  newID(t),
		DueAt:                  now.Add(time.Hour),
		Now:                    now,
		Source: workitem.Source{
			Module:     "crm",
			EntityType: "call_log",
			EntityID:   newID(t),
		},
	}
	w, err := workitem.NewAutoCreated(p)
	require.NoError(t, err)
	require.Equal(t, "crm", w.Source().Module)
	require.False(t, w.Source().IsZero())
}

// ADR 0076 W7: a task raised for a lead keeps a link to it, so the task follows the lead when it is
// reassigned. The link is a UUID or absent.
func TestNewAutoCreated_CarriesTheLeadLink(t *testing.T) {
	t.Parallel()
	lead := newID(t)
	p := workitem.AutoCreateParams{
		ID: workitem.ID(newID(t)), TenantID: tenancy.ID(newID(t)), Type: workitem.TypeFollowUp,
		Title: "Callback", AssignedToMembershipID: newID(t), AssignedByMembershipID: newID(t),
		CreatedByMembershipID: newID(t), DueAt: fixedNow.Add(time.Hour), Now: fixedNow,
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: newID(t)},
		LeadID: lead,
	}
	w, err := workitem.NewAutoCreated(p)
	require.NoError(t, err)
	require.Equal(t, lead, w.LeadID())

	p.LeadID = "not-a-uuid"
	_, err = workitem.NewAutoCreated(p)
	require.ErrorIs(t, err, workitem.ErrInvalid)

	p.LeadID = ""
	w, err = workitem.NewAutoCreated(p)
	require.NoError(t, err)
	require.Empty(t, w.LeadID())
}

func TestStart_Transitions(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	_ = w.PullEvents()
	actor := newID(t)

	require.NoError(t, w.Start(actor, now))
	require.Equal(t, workitem.StateInProgress, w.State())
	evs := w.PullEvents()
	require.Len(t, evs, 1)
	_, ok := evs[0].(workitem.StartedEvent)
	require.True(t, ok)
}

func TestStart_IdempotentOnSelf(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	_ = w.PullEvents()
	actor := newID(t)
	require.NoError(t, w.Start(actor, now))
	_ = w.PullEvents()
	require.NoError(t, w.Start(actor, now))
	require.Empty(t, w.PullEvents()) // no event on idempotent re-start
}

func TestStart_RejectsTerminal(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	actor := newID(t)
	require.NoError(t, w.Complete(actor, now))

	err := w.Start(actor, now)
	require.ErrorIs(t, err, workitem.ErrConflict)
}

func TestStart_RejectsOverdue(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.MarkOverdue(now))

	err := w.Start(newID(t), now)
	require.ErrorIs(t, err, workitem.ErrConflict)
}

func TestComplete_Transitions(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	_ = w.PullEvents()
	actor := newID(t)
	require.NoError(t, w.Complete(actor, now))
	require.Equal(t, workitem.StateCompleted, w.State())
	require.False(t, w.CompletedAt().IsZero())
	evs := w.PullEvents()
	require.Len(t, evs, 1)
}

func TestComplete_FromInProgress(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	actor := newID(t)
	require.NoError(t, w.Start(actor, now))
	require.NoError(t, w.Complete(actor, now))
	require.Equal(t, workitem.StateCompleted, w.State())
}

func TestComplete_FromOverdue(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.MarkOverdue(now))
	require.NoError(t, w.Complete(newID(t), now))
	require.Equal(t, workitem.StateCompleted, w.State())
}

func TestComplete_IdempotentOnSelf(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	actor := newID(t)
	require.NoError(t, w.Complete(actor, now))
	_ = w.PullEvents()
	require.NoError(t, w.Complete(actor, now))
	require.Empty(t, w.PullEvents())
}

func TestComplete_RejectsCancelled(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.Cancel(newID(t), "dup", now))
	err := w.Complete(newID(t), now)
	require.ErrorIs(t, err, workitem.ErrConflict)
}

func TestCancel_RequiresReason(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	err := w.Cancel(newID(t), "  ", now)
	require.ErrorIs(t, err, workitem.ErrInvalid)
}

func TestCancel_Transitions(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	_ = w.PullEvents()
	actor := newID(t)
	require.NoError(t, w.Cancel(actor, "no longer relevant", now))
	require.Equal(t, workitem.StateCancelled, w.State())
	require.Equal(t, "no longer relevant", w.CancellationReason())
	evs := w.PullEvents()
	require.Len(t, evs, 1)
	cancel, ok := evs[0].(workitem.CancelledEvent)
	require.True(t, ok)
	require.Equal(t, "no longer relevant", cancel.Reason)
}

func TestCancel_StrictIdempotent(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	actor := newID(t)
	require.NoError(t, w.Cancel(actor, "dup", now))
	_ = w.PullEvents()
	require.NoError(t, w.Cancel(actor, "dup", now)) // same reason → no-op
	require.Empty(t, w.PullEvents())

	err := w.Cancel(actor, "different reason", now)
	require.ErrorIs(t, err, workitem.ErrConflict)
}

func TestCancel_RejectsCompleted(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.Complete(newID(t), now))
	err := w.Cancel(newID(t), "too late", now)
	require.ErrorIs(t, err, workitem.ErrConflict)
}

func TestMarkOverdue_FromPending(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	_ = w.PullEvents()
	require.NoError(t, w.MarkOverdue(now))
	require.Equal(t, workitem.StateOverdue, w.State())
	evs := w.PullEvents()
	require.Len(t, evs, 1)
	_, ok := evs[0].(workitem.OverdueEvent)
	require.True(t, ok)
}

func TestMarkOverdue_FromInProgress(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.Start(newID(t), now))
	_ = w.PullEvents()
	require.NoError(t, w.MarkOverdue(now))
	require.Equal(t, workitem.StateOverdue, w.State())
}

func TestMarkOverdue_IdempotentSelfAndTerminal(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.MarkOverdue(now))
	_ = w.PullEvents()
	require.NoError(t, w.MarkOverdue(now)) // already overdue
	require.Empty(t, w.PullEvents())

	w2 := mustNewManual(t, now)
	require.NoError(t, w2.Complete(newID(t), now))
	_ = w2.PullEvents()
	require.NoError(t, w2.MarkOverdue(now)) // completed: silent no-op
	require.Empty(t, w2.PullEvents())
}

func TestReassign_Transitions(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	_ = w.PullEvents()
	newAssignee := newID(t)
	actor := newID(t)
	require.NoError(t, w.Reassign(newAssignee, actor, "balancing load", now))
	require.Equal(t, newAssignee, w.AssignedToMembershipID())
	evs := w.PullEvents()
	require.Len(t, evs, 1)
	r, ok := evs[0].(workitem.ReassignedEvent)
	require.True(t, ok)
	require.Equal(t, newAssignee, r.NewAssigneeMembershipID)
}

// ADR 0076 L6: the moves of one bulk call share a batch id, so "who moved these tasks, and why"
// reads as one event.
func TestReassignInBatch_StampsTheEvent(t *testing.T) {
	t.Parallel()
	w := mustNewManual(t, fixedNow)
	_ = w.PullEvents()
	batch := newID(t)
	require.NoError(t, w.ReassignInBatch(newID(t), newID(t), "leaver", batch, fixedNow))
	r, ok := w.PullEvents()[0].(workitem.ReassignedEvent)
	require.True(t, ok)
	require.Equal(t, batch, r.BatchID)

	require.ErrorIs(t, w.ReassignInBatch(newID(t), newID(t), "x", "not-a-uuid", fixedNow), workitem.ErrInvalid)
}

// Review G4 scope I-2: a reassignment makes the reassigner the task's assigner, so "assigned by me"
// no longer lets the previous holder (who was also the assigner of a self-assigned task) in.
// created_by stays the permanent stamp; an idempotent no-op changes nothing.
func TestReassign_MakesTheReassignerTheAssigner(t *testing.T) {
	t.Parallel()
	w := mustNewManual(t, fixedNow)
	created := w.CreatedByMembershipID()
	reassigner := newID(t)
	require.NoError(t, w.Reassign(newID(t), reassigner, "moved", fixedNow))
	require.Equal(t, reassigner, w.AssignedByMembershipID())
	require.Equal(t, created, w.CreatedByMembershipID())

	same := mustNewManual(t, fixedNow)
	before := same.AssignedByMembershipID()
	require.NoError(t, same.Reassign(same.AssignedToMembershipID(), newID(t), "", fixedNow))
	require.Equal(t, before, same.AssignedByMembershipID())
}

// I-6: a reason the outbox (jsonb) or the history cannot hold is refused by the domain with the
// field-named textlimit error, so it is a 422 and never a 500.
func TestReassign_ReasonIsBounded(t *testing.T) {
	t.Parallel()
	for name, reason := range map[string]string{"NUL": "a\x00b", "too long": strings.Repeat("a", 1001)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := mustNewManual(t, fixedNow)
			_ = w.PullEvents()
			require.ErrorIs(t, w.Reassign(newID(t), newID(t), reason, fixedNow), textlimit.ErrInvalid)
			require.Empty(t, w.PullEvents())
		})
	}
	w := mustNewManual(t, fixedNow)
	require.NoError(t, w.Reassign(newID(t), newID(t), strings.Repeat("a", 1000), fixedNow))
}

func TestReassign_IdempotentSelf(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	current := w.AssignedToMembershipID()
	_ = w.PullEvents()
	require.NoError(t, w.Reassign(current, newID(t), "", now))
	require.Empty(t, w.PullEvents())
}

func TestReassign_RejectsTerminal(t *testing.T) {
	t.Parallel()
	now := fixedNow
	w := mustNewManual(t, now)
	require.NoError(t, w.Complete(newID(t), now))
	err := w.Reassign(newID(t), newID(t), "", now)
	require.ErrorIs(t, err, workitem.ErrConflict)
}

func TestUnmarshalFromDB_PreservesFields(t *testing.T) {
	t.Parallel()
	now := fixedNow
	snap := workitem.Snapshot{
		ID:                     workitem.ID(newID(t)),
		TenantID:               tenancy.ID(newID(t)),
		Type:                   workitem.TypeFollowUp,
		Priority:               workitem.PriorityHigh,
		State:                  workitem.StateInProgress,
		Title:                  "Snap",
		AssignedToMembershipID: newID(t),
		AssignedByMembershipID: newID(t),
		DueAt:                  now.Add(time.Hour),
		CreatedAt:              now,
		CreatedByMembershipID:  newID(t),
	}
	w := workitem.UnmarshalFromDB(snap)
	require.Equal(t, snap.ID, w.ID())
	require.Equal(t, snap.State, w.State())
	require.Equal(t, snap.Priority, w.Priority())
	require.Empty(t, w.PullEvents()) // rehydration emits no event
}

func TestSource_ValidateMixed(t *testing.T) {
	t.Parallel()
	now := fixedNow
	// partial source → invalid
	p := workitem.AutoCreateParams{
		ID:                     workitem.ID(newID(t)),
		TenantID:               tenancy.ID(newID(t)),
		Type:                   workitem.TypeFollowUp,
		Priority:               workitem.PriorityHigh,
		Title:                  "X",
		AssignedToMembershipID: newID(t),
		AssignedByMembershipID: newID(t),
		CreatedByMembershipID:  newID(t),
		DueAt:                  now.Add(time.Hour),
		Now:                    now,
		Source: workitem.Source{
			Module:     "crm",
			EntityType: "", // partial
			EntityID:   newID(t),
		},
	}
	_, err := workitem.NewAutoCreated(p)
	require.ErrorIs(t, err, workitem.ErrInvalid)
}

func TestParsers(t *testing.T) {
	t.Parallel()
	tp, err := workitem.ParseType("manual")
	require.NoError(t, err)
	require.Equal(t, workitem.TypeManual, tp)

	_, err = workitem.ParseType("nope")
	require.ErrorIs(t, err, workitem.ErrInvalid)

	pr, err := workitem.ParsePriority("")
	require.NoError(t, err)
	require.Equal(t, workitem.PriorityMedium, pr)

	st, err := workitem.ParseState("overdue")
	require.NoError(t, err)
	require.Equal(t, workitem.StateOverdue, st)
}

// mustNewManual is the test helper that fails fast on unexpected
// invariant violations during setup. Pinned to a fixed `now` so tests
// remain deterministic.
func mustNewManual(t *testing.T, now time.Time) *workitem.WorkItem {
	t.Helper()
	w, err := workitem.NewManual(sampleParams(t, now))
	require.NoError(t, err)
	return w
}

// ADR 0077: a task moved by platform staff names the operator and no member, and keeps its assigner
// (staff is nobody of the company, so nobody becomes "the one who assigned it").
func TestReassignInBatchAs_StaffNamesTheOperatorAndKeepsTheAssigner(t *testing.T) {
	t.Parallel()
	w := mustNewManual(t, fixedNow)
	_ = w.PullEvents()
	assigner := w.AssignedByMembershipID()
	operator := newID(t)
	require.NoError(t, w.ReassignInBatchAs(newID(t), "", operator, "Left the company", newID(t), fixedNow))
	ev, ok := w.PullEvents()[0].(workitem.ReassignedEvent)
	require.True(t, ok)
	require.Empty(t, ev.ReassignedByMembershipID)
	require.Equal(t, operator, ev.ActOperatorID)
	require.Equal(t, assigner, w.AssignedByMembershipID())

	require.ErrorIs(t, w.ReassignInBatchAs(newID(t), "", "", "", "", fixedNow), workitem.ErrInvalid)
	require.ErrorIs(t, w.ReassignInBatchAs(newID(t), newID(t), newID(t), "", "", fixedNow), workitem.ErrInvalid)
}
