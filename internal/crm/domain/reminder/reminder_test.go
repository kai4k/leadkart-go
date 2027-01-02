package reminder_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// Pinned IDs used across the table-driven tests below. UUIDv7-shaped so
// uuid.Parse accepts them but the actual layout doesn't matter — the
// aggregate validation only checks parseability.
const (
	testReminderID = reminder.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	testTenantID   = tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0002")
	testLeadID     = crmlead.ID("01923400-0000-7000-8000-aaaaaaaa0003")
	testAssignee   = "01923400-0000-7000-8000-aaaaaaaa0004"
	testCreator    = "01923400-0000-7000-8000-aaaaaaaa0005"
	testCallLogID  = "01923400-0000-7000-8000-aaaaaaaa0006"
)

func pinnedNow() time.Time {
	return time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
}

func pinnedDueAt() time.Time {
	return time.Date(2026, 6, 3, 11, 0, 0, 0, time.UTC)
}

// ----- Factory: NewCallbackReminder -----------------------------------------

func TestNewCallbackReminder_HappyPath(t *testing.T) {
	t.Parallel()
	r, err := reminder.NewCallbackReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, testCreator, testCallLogID,
		pinnedDueAt(), "called back", pinnedNow(),
	)
	if err != nil {
		t.Fatalf("NewCallbackReminder: %v", err)
	}
	if r.ID() != testReminderID {
		t.Fatalf("ID: %q", r.ID())
	}
	if r.Type() != reminder.TypeCallback {
		t.Fatalf("Type: %q", r.Type())
	}
	if r.State() != reminder.StatePending {
		t.Fatalf("State: %q", r.State())
	}
	if r.SourceCallLogID() != testCallLogID {
		t.Fatalf("SourceCallLogID: %q", r.SourceCallLogID())
	}
	if !r.DueAt().Equal(pinnedDueAt()) {
		t.Fatalf("DueAt: %v", r.DueAt())
	}
	evs := r.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	if _, ok := evs[0].(reminder.CreatedEvent); !ok {
		t.Fatalf("event: %T", evs[0])
	}
}

func TestNewCallbackReminder_RequiresSourceCallLogID(t *testing.T) {
	t.Parallel()
	_, err := reminder.NewCallbackReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, testCreator, "",
		pinnedDueAt(), "", pinnedNow(),
	)
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want ErrInvalid for empty SourceCallLogID, got %v", err)
	}
}

func TestNewCallbackReminder_RejectsMalformedSourceCallLogID(t *testing.T) {
	t.Parallel()
	_, err := reminder.NewCallbackReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, testCreator, "not-a-uuid",
		pinnedDueAt(), "", pinnedNow(),
	)
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

// ----- Factory: NewMatureLeadReminder ---------------------------------------

func TestNewMatureLeadReminder_HappyPath(t *testing.T) {
	t.Parallel()
	r, err := reminder.NewMatureLeadReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, pinnedDueAt(), "3 months no reorder", pinnedNow(),
	)
	if err != nil {
		t.Fatalf("NewMatureLeadReminder: %v", err)
	}
	if r.Type() != reminder.TypeMatureLead {
		t.Fatalf("Type: %q", r.Type())
	}
	if r.SourceCallLogID() != "" {
		t.Fatalf("mature-lead should not carry source_call_log_id, got %q", r.SourceCallLogID())
	}
	if r.CreatedByMembershipID() != "" {
		t.Fatalf("mature-lead should be system-created (empty CreatedBy), got %q", r.CreatedByMembershipID())
	}
}

// ----- Factory: NewManualReminder -------------------------------------------

func TestNewManualReminder_HappyPath(t *testing.T) {
	t.Parallel()
	r, err := reminder.NewManualReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, testCreator, pinnedDueAt(), "follow up", pinnedNow(),
	)
	if err != nil {
		t.Fatalf("NewManualReminder: %v", err)
	}
	if r.Type() != reminder.TypeManual {
		t.Fatalf("Type: %q", r.Type())
	}
	if r.CreatedByMembershipID() != testCreator {
		t.Fatalf("CreatedBy: %q", r.CreatedByMembershipID())
	}
}

// ADR 0076 L4: while the assignee has left, the nearest active manager is responsible for a pending
// reminder, recorded on the reminder itself. The assignee stays as it was (the trail still reads
// "X's reminder"); reassignment hands it to the new assignee and ends the stand-in; a finished
// reminder is history and takes no stand-in.
func TestReminder_ResponsibleStandsInForALeaver(t *testing.T) {
	t.Parallel()
	const manager = "01923400-0000-7000-8000-aaaaaaaa0008"
	const newOwner = "01923400-0000-7000-8000-aaaaaaaa0009"
	r, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), "follow up", pinnedNow())
	if err != nil {
		t.Fatal(err)
	}
	if r.ResponsibleMembershipID() != "" {
		t.Fatalf("a fresh reminder has no stand-in, got %q", r.ResponsibleMembershipID())
	}
	if err := r.StandInFor(manager); err != nil || r.ResponsibleMembershipID() != manager || r.AssignedToMembershipID() != testAssignee {
		t.Fatalf("StandInFor: %v, responsible %q, assignee %q", err, r.ResponsibleMembershipID(), r.AssignedToMembershipID())
	}
	if err := r.StandInFor("nope"); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("a malformed manager: %v, want ErrInvalid", err)
	}
	if err := r.StandInFor(""); err != nil || r.ResponsibleMembershipID() != "" {
		t.Fatalf("clearing the stand-in: %v, responsible %q", err, r.ResponsibleMembershipID())
	}
	if err := r.StandInFor(manager); err != nil {
		t.Fatal(err)
	}
	if err := r.Reassign(newOwner, testCreator, "lead moved", "", pinnedNow()); err != nil || r.ResponsibleMembershipID() != "" {
		t.Fatalf("reassignment ends the stand-in: %v, responsible %q", err, r.ResponsibleMembershipID())
	}
	if err := r.Cancel(testCreator, "done", pinnedNow()); err != nil {
		t.Fatal(err)
	}
	if err := r.StandInFor(manager); !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("a cancelled reminder: %v, want ErrConflict", err)
	}
}

// A reminder nobody acted on becomes due again, and its notice goes out again; a finished one stays.
func TestReminder_RepeatMakesAPendingReminderDueAgain(t *testing.T) {
	t.Parallel()
	first := pinnedNow()
	r, err := reminder.NewMatureLeadReminder(reminder.ID("01923400-0000-7000-8000-000000000001"), "01923400-0000-7000-8000-000000000002",
		"01923400-0000-7000-8000-000000000003", testAssignee, first, "old", first)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MarkDueNotified(first) {
		t.Fatal("first notice")
	}
	later := first.AddDate(0, 0, 30)
	r.PullEvents()
	if err := r.Repeat("still none", "", later); err != nil {
		t.Fatal(err)
	}
	// The due time moved, so the lead's next follow-up has to hear of it; the system moved it, so By is empty.
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events %v, want one RescheduledEvent", events)
	}
	if e, ok := events[0].(reminder.RescheduledEvent); !ok || !e.FromDueAt.Equal(first) || !e.ToDueAt.Equal(later) || e.By != "" {
		t.Fatalf("event %#v", events[0])
	}
	if !r.DueAt().Equal(later) || r.Notes() != "still none" || !r.MarkDueNotified(later) {
		t.Fatalf("due %v, notes %q: want due again and notified again", r.DueAt(), r.Notes())
	}
	if err := r.Cancel(testCreator, "done", later); err != nil {
		t.Fatal(err)
	}
	if err := r.Repeat("x", "", later); !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("a cancelled reminder: %v, want ErrConflict", err)
	}
}

// ADR 0076 W7: a pending reminder follows its lead to the new assignee; a finished one stays as it was.
func TestReminder_ReassignOnlyWhilePending(t *testing.T) {
	t.Parallel()
	const newOwner = "01923400-0000-7000-8000-aaaaaaaa0009"
	r, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), "follow up", pinnedNow())
	if err != nil {
		t.Fatal(err)
	}
	_ = r.PullEvents() // the creation event
	const batch = "01923400-0000-7000-8000-bbbbbbbb0001"
	if err := r.Reassign(newOwner, testCreator, "the lead moved", batch, pinnedNow()); err != nil || r.AssignedToMembershipID() != newOwner {
		t.Fatalf("Reassign: %v, assignee %q", err, r.AssignedToMembershipID())
	}
	// I-3: the move is an event naming who moved it from whom to whom, why and in which batch
	evs := r.PullEvents()
	ev, ok := evs[0].(reminder.ReassignedEvent)
	if len(evs) != 1 || !ok || ev.PreviousAssignee != testAssignee || ev.NewAssignee != newOwner || ev.ReassignedByMembershipID != testCreator || ev.Reason != "the lead moved" || ev.BatchID != batch {
		t.Fatalf("events %+v, want one ReassignedEvent %s -> %s by %s", evs, testAssignee, newOwner, testCreator)
	}
	if r.CreatedByMembershipID() != testCreator {
		t.Fatalf("attribution changed to %q", r.CreatedByMembershipID())
	}
	if err := r.Reassign("nope", testCreator, "", "", pinnedNow()); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("a malformed assignee: %v, want ErrInvalid", err)
	}
	if err := r.Reassign(newOwner, testCreator, "again", "", pinnedNow()); err != nil || len(r.PullEvents()) != 0 {
		t.Fatalf("reassigning to the current assignee: %v, want a silent no-op", err)
	}
	if err := r.Cancel(testCreator, "done", pinnedNow()); err != nil {
		t.Fatal(err)
	}
	if err := r.Reassign(testAssignee, testCreator, "", "", pinnedNow()); !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("a cancelled reminder: %v, want ErrConflict", err)
	}
}

func TestNewManualReminder_RequiresCreatedBy(t *testing.T) {
	t.Parallel()
	_, err := reminder.NewManualReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, "", pinnedDueAt(), "", pinnedNow(),
	)
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want ErrInvalid for empty CreatedBy, got %v", err)
	}
}

// ----- Factory: shared invariant gates --------------------------------------

func TestFactory_RejectsInvalidInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   reminder.ID
		ten  tenancy.ID
		lead crmlead.ID
		who  string
		due  time.Time
		note string
		now  time.Time
	}{
		{"zero id", "", testTenantID, testLeadID, testAssignee, pinnedDueAt(), "", pinnedNow()},
		{"malformed id", reminder.ID("not-a-uuid"), testTenantID, testLeadID, testAssignee, pinnedDueAt(), "", pinnedNow()},
		{"zero tenant id", testReminderID, tenancy.ID(""), testLeadID, testAssignee, pinnedDueAt(), "", pinnedNow()},
		{"zero lead id", testReminderID, testTenantID, crmlead.ID(""), testAssignee, pinnedDueAt(), "", pinnedNow()},
		{"empty assignee", testReminderID, testTenantID, testLeadID, "", pinnedDueAt(), "", pinnedNow()},
		{"zero due at", testReminderID, testTenantID, testLeadID, testAssignee, time.Time{}, "", pinnedNow()},
		{"zero now", testReminderID, testTenantID, testLeadID, testAssignee, pinnedDueAt(), "", time.Time{}},
		{"overlong notes", testReminderID, testTenantID, testLeadID, testAssignee, pinnedDueAt(), strings.Repeat("x", 2001), pinnedNow()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := reminder.NewMatureLeadReminder(tc.id, tc.ten, tc.lead, tc.who, tc.due, tc.note, tc.now)
			if !errors.Is(err, reminder.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

// ----- State machine: MarkSent ----------------------------------------------

func TestMarkSent_HappyPath(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents() // drain CreatedEvent
	if err := r.MarkSent(testCreator, pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("MarkSent: %v", err)
	}
	if r.State() != reminder.StateSent {
		t.Fatalf("State: %q", r.State())
	}
	if r.SentAt().IsZero() {
		t.Fatal("SentAt should be set")
	}
	evs := r.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	if _, ok := evs[0].(reminder.MarkedSentEvent); !ok {
		t.Fatalf("event: %T", evs[0])
	}
}

// ClosedAt is the instant a reminder left the pending set (the sort key of a lead's closed reminders):
// when it was sent, or when it was cancelled; zero while it is pending.
func TestClosedAt_IsTheInstantTheReminderLeftPending(t *testing.T) {
	t.Parallel()
	pending := mustNewPending(t)
	if !pending.ClosedAt().IsZero() {
		t.Fatalf("a pending reminder has no closed instant, got %v", pending.ClosedAt())
	}
	sent, cancelled := mustNewPending(t), mustNewPending(t)
	sentAt, cancelledAt := pinnedNow().Add(time.Hour), pinnedNow().Add(2*time.Hour)
	if err := sent.MarkSent(testCreator, sentAt); err != nil {
		t.Fatal(err)
	}
	if err := cancelled.Cancel(testCreator, "done", cancelledAt); err != nil {
		t.Fatal(err)
	}
	if !sent.ClosedAt().Equal(sentAt) || !cancelled.ClosedAt().Equal(cancelledAt) {
		t.Fatalf("closed instants: sent %v (want %v), cancelled %v (want %v)", sent.ClosedAt(), sentAt, cancelled.ClosedAt(), cancelledAt)
	}
}

func TestMarkSent_RejectsAlreadySent(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	if err := r.MarkSent(testCreator, pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("first MarkSent: %v", err)
	}
	err := r.MarkSent(testCreator, pinnedNow().Add(2*time.Hour))
	if !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("want ErrConflict on double MarkSent, got %v", err)
	}
}

func TestMarkSent_RejectsCancelled(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	if err := r.Cancel(testCreator, "user changed mind", pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	_ = r.PullEvents()
	err := r.MarkSent(testCreator, pinnedNow().Add(2*time.Hour))
	if !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("want ErrConflict on MarkSent after Cancel, got %v", err)
	}
}

func TestMarkSent_RequiresActor(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	if err := r.MarkSent("", pinnedNow().Add(time.Hour)); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want ErrInvalid for empty markedBy, got %v", err)
	}
}

// ----- State machine: Cancel ------------------------------------------------

func TestCancel_HappyPath(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	if err := r.Cancel(testCreator, "duplicate of #42", pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if r.State() != reminder.StateCancelled {
		t.Fatalf("State: %q", r.State())
	}
	if r.CancelReason() != "duplicate of #42" {
		t.Fatalf("CancelReason: %q", r.CancelReason())
	}
	evs := r.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	if _, ok := evs[0].(reminder.CancelledEvent); !ok {
		t.Fatalf("event: %T", evs[0])
	}
}

func TestCancel_RequiresReason(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	err := r.Cancel(testCreator, "   ", pinnedNow().Add(time.Hour))
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want ErrInvalid for empty reason, got %v", err)
	}
}

func TestCancel_RejectsOverlongReason(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	err := r.Cancel(testCreator, strings.Repeat("x", 1001), pinnedNow().Add(time.Hour))
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want ErrInvalid for overlong reason, got %v", err)
	}
}

func TestCancel_RejectsAfterSent(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	if err := r.MarkSent(testCreator, pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("MarkSent: %v", err)
	}
	_ = r.PullEvents()
	err := r.Cancel(testCreator, "too late", pinnedNow().Add(2*time.Hour))
	if !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("want ErrConflict on Cancel after Sent, got %v", err)
	}
}

func TestCancel_RejectsDoubleCancel(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	if err := r.Cancel(testCreator, "first", pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("first cancel: %v", err)
	}
	_ = r.PullEvents()
	err := r.Cancel(testCreator, "second", pinnedNow().Add(2*time.Hour))
	if !errors.Is(err, reminder.ErrConflict) {
		t.Fatalf("want ErrConflict on double cancel, got %v", err)
	}
}

// ----- Enum parse -----------------------------------------------------------

func TestParseType_Catalogue(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"callback", "mature_lead", "manual"} {
		got, err := reminder.ParseType(raw)
		if err != nil {
			t.Fatalf("ParseType(%q): %v", raw, err)
		}
		if got.String() != raw {
			t.Fatalf("ParseType(%q) -> %q", raw, got)
		}
	}
}

func TestParseType_Unknown(t *testing.T) {
	t.Parallel()
	_, err := reminder.ParseType("invented")
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("ParseType unknown: %v", err)
	}
}

func TestParseState_Catalogue(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"pending", "sent", "cancelled"} {
		got, err := reminder.ParseState(raw)
		if err != nil {
			t.Fatalf("ParseState(%q): %v", raw, err)
		}
		if got.String() != raw {
			t.Fatalf("ParseState(%q) -> %q", raw, got)
		}
	}
}

func TestParseState_Unknown(t *testing.T) {
	t.Parallel()
	_, err := reminder.ParseState("invented")
	if !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("ParseState unknown: %v", err)
	}
}

// ----- Helpers --------------------------------------------------------------

func mustNewPending(t *testing.T) *reminder.Reminder {
	t.Helper()
	r, err := reminder.NewManualReminder(
		testReminderID, testTenantID, testLeadID,
		testAssignee, testCreator, pinnedDueAt(), "ping the prospect", pinnedNow(),
	)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return r
}

// I6: a cancel reason over its limit is a field-named, stable refusal.
func TestCancel_ReasonTooLong_IsTextLimit(t *testing.T) {
	t.Parallel()
	r := mustNewPending(t)
	_ = r.PullEvents()
	err := r.Cancel(testCreator, strings.Repeat("x", 1001), pinnedNow().Add(time.Hour))
	te, ok := textlimit.Of(err)
	if !errors.Is(err, reminder.ErrInvalid) || !ok || te.Code() != "reason_too_long" {
		t.Fatalf("want ErrInvalid + reason_too_long, got %v", err)
	}
}

// ----- Reschedule -----------------------------------------------------------

func newPendingReminder(t *testing.T) *reminder.Reminder {
	t.Helper()
	r, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), "follow up", pinnedNow())
	if err != nil {
		t.Fatal(err)
	}
	_ = r.PullEvents() // the creation event
	return r
}

func TestReminder_RescheduleOnlyPendingAndForward(t *testing.T) {
	t.Parallel()
	to := pinnedNow().Add(72 * time.Hour)
	r := newPendingReminder(t)
	if err := r.Reschedule(pinnedNow(), nil, testCreator, pinnedNow()); !errors.Is(err, reminder.ErrDueInPast) {
		t.Fatalf("a time that is not after now: %v, want ErrDueInPast", err)
	}
	if err := r.Reschedule(pinnedNow().Add(-time.Hour), nil, testCreator, pinnedNow()); !errors.Is(err, reminder.ErrDueInPast) {
		t.Fatalf("a time in the past: %v, want ErrDueInPast", err)
	}
	if err := r.Reschedule(to, nil, "nope", pinnedNow()); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("a malformed actor: %v, want ErrInvalid", err)
	}
	if len(r.PullEvents()) != 0 || !r.DueAt().Equal(pinnedDueAt()) {
		t.Fatal("a refused reschedule changed the reminder")
	}
	if err := r.Reschedule(to, nil, testCreator, pinnedNow()); err != nil || !r.DueAt().Equal(to) {
		t.Fatalf("Reschedule: %v, due %v", err, r.DueAt())
	}
	if r.Notes() != "follow up" {
		t.Fatalf("notes %q changed without being given", r.Notes())
	}
	evs := r.PullEvents()
	ev, ok := evs[0].(reminder.RescheduledEvent)
	if len(evs) != 1 || !ok || !ev.FromDueAt.Equal(pinnedDueAt()) || !ev.ToDueAt.Equal(to) || ev.By != testCreator || ev.LeadID != testLeadID {
		t.Fatalf("events %+v, want one RescheduledEvent %v -> %v by %s", evs, pinnedDueAt(), to, testCreator)
	}
	note := "ask for the new rate card"
	if err := r.Reschedule(to.Add(time.Hour), &note, testCreator, pinnedNow()); err != nil || r.Notes() != note {
		t.Fatalf("Reschedule with a note: %v, notes %q", err, r.Notes())
	}
	long := strings.Repeat("x", 2001)
	if err := r.Reschedule(to.Add(2*time.Hour), &long, testCreator, pinnedNow()); !errors.Is(err, textlimit.ErrInvalid) {
		t.Fatalf("an overlong note: %v, want textlimit.ErrInvalid", err)
	}
	_ = r.PullEvents()
	if err := r.Cancel(testCreator, "done", pinnedNow()); err != nil {
		t.Fatal(err)
	}
	if err := r.Reschedule(to.Add(time.Hour), nil, testCreator, pinnedNow()); !errors.Is(err, reminder.ErrNotPending) {
		t.Fatalf("a cancelled reminder: %v, want ErrNotPending", err)
	}
}

func TestReminder_RescheduleToTheSameTimeChangesNothing(t *testing.T) {
	t.Parallel()
	r := newPendingReminder(t)
	if err := r.Reschedule(pinnedDueAt(), nil, testCreator, pinnedNow()); err != nil || len(r.PullEvents()) != 0 {
		t.Fatalf("the same time: %v, want a silent no-op", err)
	}
}

func TestReminder_RescheduleRearmsTheDueNotice(t *testing.T) {
	t.Parallel()
	r := newPendingReminder(t)
	if !r.DueNotifiedAt().IsZero() {
		t.Fatal("a new reminder has had no due notice")
	}
	first := pinnedDueAt().Add(time.Minute)
	if raised := r.MarkDueNotified(first); !raised || !r.DueNotifiedAt().Equal(first) {
		t.Fatalf("MarkDueNotified: %v, at %v", raised, r.DueNotifiedAt())
	}
	if r.MarkDueNotified(first.Add(time.Minute)) {
		t.Fatal("a second MarkDueNotified for the same due time must raise nothing")
	}
	if err := r.Reschedule(first.Add(48*time.Hour), nil, testCreator, first); err != nil {
		t.Fatal(err)
	}
	if !r.DueNotifiedAt().IsZero() {
		t.Fatal("a rescheduled reminder must notify again at its new time")
	}
	if !r.MarkDueNotified(first.Add(49 * time.Hour)) {
		t.Fatal("the rescheduled reminder's due notice must be armed")
	}
}

func TestReminder_DueNoticeIsRaisedOnceWithinTheLeadWindow(t *testing.T) {
	t.Parallel()
	r := newPendingReminder(t)
	if r.MarkDueNotified(pinnedDueAt().Add(-reminder.DueNoticeLead - time.Minute)) {
		t.Fatal("a notice before its lead window")
	}
	if len(r.PullEvents()) != 0 || !r.DueNotifiedAt().IsZero() {
		t.Fatal("a refused notice changed the reminder")
	}
	at := pinnedDueAt().Add(-reminder.DueNoticeLead)
	if !r.MarkDueNotified(at) {
		t.Fatal("no notice at the start of the lead window")
	}
	evs := r.PullEvents()
	ev, ok := evs[0].(reminder.DueEvent)
	if len(evs) != 1 || !ok || ev.AssignedTo != testAssignee || !ev.DueAt.Equal(pinnedDueAt()) || ev.LeadID != testLeadID || ev.Responsible != "" || ev.Type != reminder.TypeManual {
		t.Fatalf("events %+v, want one DueEvent for the assignee at %v", evs, pinnedDueAt())
	}
	if r.MarkDueNotified(at.Add(time.Minute)) || len(r.PullEvents()) != 0 {
		t.Fatal("a second notice for the same due time")
	}
	cancelled := newPendingReminder(t)
	if err := cancelled.Cancel(testCreator, "done", pinnedNow()); err != nil {
		t.Fatal(err)
	}
	_ = cancelled.PullEvents()
	if cancelled.MarkDueNotified(pinnedDueAt()) || len(cancelled.PullEvents()) != 0 {
		t.Fatal("a cancelled reminder must not be noticed")
	}
}

func TestInBatch_TheCreatedEventNamesTheBatch(t *testing.T) {
	t.Parallel()
	r, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), "", pinnedNow())
	if err != nil {
		t.Fatalf("NewManualReminder: %v", err)
	}
	const batch = "01923400-0000-7000-8000-bbbbbbbb0001"
	r.InBatch(batch)
	evs := r.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if e, ok := evs[0].(reminder.CreatedEvent); !ok || e.BatchID != batch {
		t.Fatalf("event = %#v, want a CreatedEvent with BatchID %q", evs[0], batch)
	}
}

// M2: reminder notes (2000) and the cancel reason (1000) are limited in
// CHARACTERS (CHECK on length()); the domain used to count bytes and refuse
// valid Hindi from 667 / 334 letters.
func TestReminder_TextLimitsCountCharactersNotBytes(t *testing.T) {
	t.Parallel()
	dev := func(n int) string { return strings.Repeat("क", n) }
	if _, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), dev(2000), pinnedNow()); err != nil {
		t.Fatalf("2000 Devanagari characters of notes must be accepted: %v", err)
	}
	_, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), dev(2001), pinnedNow())
	if te, ok := textlimit.Of(err); !errors.Is(err, reminder.ErrInvalid) || !ok || te.Code() != "notes_too_long" || te.Unit != textlimit.UnitChars {
		t.Fatalf("2001 characters of notes must be refused in characters, got %v", err)
	}

	if err := mustNewPending(t).Cancel(testCreator, dev(1000), pinnedNow().Add(time.Hour)); err != nil {
		t.Fatalf("a cancel reason of 1000 Devanagari characters must be accepted: %v", err)
	}
	err = mustNewPending(t).Cancel(testCreator, dev(1001), pinnedNow().Add(time.Hour))
	if te, ok := textlimit.Of(err); !errors.Is(err, reminder.ErrInvalid) || !ok || te.Code() != "reason_too_long" || te.Unit != textlimit.UnitChars {
		t.Fatalf("1001 characters of cancel reason must be refused in characters, got %v", err)
	}
}

// ADR 0077: a reminder moved by platform staff names the operator and no member.
func TestReminder_ReassignByStaffNamesTheOperatorAndNoMember(t *testing.T) {
	t.Parallel()
	const newOwner = "01923400-0000-7000-8000-aaaaaaaa0009"
	r, err := reminder.NewManualReminder(testReminderID, testTenantID, testLeadID, testAssignee, testCreator, pinnedDueAt(), "follow up", pinnedNow())
	if err != nil {
		t.Fatal(err)
	}
	_ = r.PullEvents()
	if err := r.ReassignAs(newOwner, "", testCreator, "Left the company", "", pinnedNow()); err != nil {
		t.Fatalf("ReassignAs: %v", err)
	}
	ev, ok := r.PullEvents()[0].(reminder.ReassignedEvent)
	if !ok || ev.ReassignedByMembershipID != "" || ev.ActOperatorID != testCreator {
		t.Fatalf("event: %+v, want no member and the operator", ev)
	}
	if err := r.ReassignAs(testAssignee, "", "", "", "", pinnedNow()); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("nobody: %v, want ErrInvalid", err)
	}
	if err := r.ReassignAs(testAssignee, testCreator, testCreator, "", "", pinnedNow()); !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("both: %v, want ErrInvalid", err)
	}
}
