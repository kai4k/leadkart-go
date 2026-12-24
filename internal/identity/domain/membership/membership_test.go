package membership_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"strings"
	"testing"
	"time"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func newMembershipID(t *testing.T) memberid.ID {
	t.Helper()
	return memberid.ID(ids.NewV7().String())
}

func newPersonID(t *testing.T) person.ID {
	t.Helper()
	return person.ID(ids.NewV7().String())
}

func newTenantID(t *testing.T) tenancy.ID {
	t.Helper()
	return tenancy.ID(ids.NewV7().String())
}

// ----- Factory: New ---------------------------------------------------------

func TestNewMembership_AcceptsValid_StartsActive(t *testing.T) {
	t.Parallel()

	id := newMembershipID(t)
	pid := newPersonID(t)
	tid := newTenantID(t)

	m, err := membership.New(id, pid, tid, memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m == nil {
		t.Fatal("New returned nil")
	}
	if m.ID() != id {
		t.Errorf("ID() mismatch")
	}
	if m.PersonID() != pid {
		t.Errorf("PersonID() mismatch")
	}
	if m.TenantID() != tid {
		t.Errorf("TenantID() mismatch")
	}
	if m.Status() != membership.StatusActive {
		t.Errorf("Status() = %v, want StatusActive", m.Status())
	}
	if !m.JoinedAt().Equal(testNow) {
		t.Errorf("JoinedAt = %v", m.JoinedAt())
	}
	if !m.LeftAt().IsZero() {
		t.Errorf("LeftAt should be zero on new active membership, got %v", m.LeftAt())
	}
}

func TestMembership_BothFactoriesRecordRegistered(t *testing.T) {
	t.Parallel()

	id, pid, tid := newMembershipID(t), newPersonID(t), newTenantID(t)
	m, err := membership.New(id, pid, tid, memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("New: expected 1 event, got %d", len(events))
	}
	reg, ok := events[0].(membership.Registered)
	if !ok {
		t.Fatalf("New: event[0] = %T, want Registered", events[0])
	}
	if reg.MembershipID != id || reg.PersonID != pid || reg.TenantID != tid || reg.Source != membership.SourceManual || reg.ImportID != "" || !reg.At.Equal(testNow) {
		t.Errorf("New: Registered = %+v", reg)
	}

	in := importedInput(t)
	imp, err := membership.NewImported(in, testNow)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	events = imp.PullEvents()
	if len(events) != 1 {
		t.Fatalf("NewImported: expected 1 event, got %d", len(events))
	}
	reg, ok = events[0].(membership.Registered)
	if !ok {
		t.Fatalf("NewImported: event[0] = %T, want Registered", events[0])
	}
	if reg.MembershipID != in.ID || reg.Source != membership.SourceImport || reg.ImportID != in.ImportID || reg.ReportsTo != in.ReportsTo {
		t.Errorf("NewImported: Registered = %+v", reg)
	}
}

// The manager's Active-ness is a fact of the registration, never read again: an imported member
// carries what the import decided (and none for a member at the top of the tree), a manual one
// what the handler notes once it placed the member.
func TestRegistered_ReportsToActiveIsAFactAtRegistration(t *testing.T) {
	t.Parallel()
	registered := func(m *membership.Membership) membership.Registered {
		t.Helper()
		return m.PullEvents()[0].(membership.Registered)
	}

	in := importedInput(t)
	in.ReportsToActive = true
	m, err := membership.NewImported(in, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if r := registered(m); r.ReportsTo != in.ReportsTo || !r.ReportsToActive {
		t.Errorf("imported under an Active manager: %+v", r)
	}

	in = importedInput(t)
	in.ReportsToActive = false
	if m, err = membership.NewImported(in, testNow); err != nil {
		t.Fatal(err)
	}
	if r := registered(m); r.ReportsTo != in.ReportsTo || r.ReportsToActive {
		t.Errorf("imported under an Inactive manager: %+v", r)
	}

	in = importedInput(t)
	in.ReportsTo, in.ReportsToActive = "", true
	if m, err = membership.NewImported(in, testNow); err != nil {
		t.Fatal(err)
	}
	if r := registered(m); !r.ReportsTo.IsZero() || r.ReportsToActive {
		t.Errorf("imported at the top of the tree: %+v", r)
	}

	manual, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), memberid.ID(""), testNow)
	if err != nil {
		t.Fatal(err)
	}
	boss := newMembershipID(t)
	if err := manual.AssignManager(boss, testNow); err != nil {
		t.Fatal(err)
	}
	manual.NoteManagerActive(true)
	var got membership.Registered
	for _, e := range manual.PullEvents() {
		if r, ok := e.(membership.Registered); ok {
			got = r
		}
	}
	if got.ReportsTo != boss || !got.ReportsToActive {
		t.Errorf("manual under an Active manager: %+v", got)
	}
}

func TestNewMembership_RejectsInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		id   memberid.ID
		pid  person.ID
		tid  tenancy.ID
	}{
		{"zero id", memberid.ID(""), newPersonID(t), newTenantID(t)},
		{"zero personID", newMembershipID(t), person.ID(""), newTenantID(t)},
		{"zero tenantID", newMembershipID(t), newPersonID(t), tenancy.ID("")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := membership.New(tc.id, tc.pid, tc.tid, memberid.ID(""), testNow)
			if err == nil {
				t.Fatal("expected error")
			}
			if errs.KindOf(err) != errs.KindInvalidInput {
				t.Errorf("Kind = %v, want KindInvalidInput", errs.KindOf(err))
			}
			if !errors.Is(err, membership.ErrInvalid) {
				t.Errorf("expected errors.Is ErrInvalid")
			}
		})
	}
}

// ----- State transitions -----------------------------------------------------

// switchedOff is a member switched off (Inactive), its events drained.
func switchedOff(t *testing.T) *membership.Membership {
	t.Helper()
	m := newMembership(t)
	if err := m.SwitchOff("on leave", testNow); err != nil {
		t.Fatalf("SwitchOff: %v", err)
	}
	_ = m.PullEvents()
	return m
}

// leftMember is a member marked as left, its events drained.
func leftMember(t *testing.T) *membership.Membership {
	t.Helper()
	m := newMembership(t)
	if err := m.MarkLeft("job change", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatalf("MarkLeft: %v", err)
	}
	_ = m.PullEvents()
	return m
}

func TestSwitchOff_ActiveBecomesInactive(t *testing.T) {
	t.Parallel()
	m := newMembership(t)
	_ = m.PullEvents()

	if err := m.SwitchOff("  on leave  ", testNow); err != nil {
		t.Fatalf("SwitchOff: %v", err)
	}
	if m.Status() != membership.StatusInactive {
		t.Errorf("Status = %v, want StatusInactive", m.Status())
	}
	if !m.LeftAt().IsZero() {
		t.Errorf("LeftAt = %v, want zero (a switched-off member has not left)", m.LeftAt())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev, ok := events[0].(membership.SwitchedOffEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want SwitchedOffEvent", events[0])
	}
	if ev.Reason != "on leave" || ev.MembershipID != m.ID() || ev.PersonID != m.PersonID() || ev.TenantID != m.TenantID() || !ev.At.Equal(testNow) {
		t.Errorf("event = %#v, want the trimmed reason and the member's ids", ev)
	}

	if err := m.SwitchOff("again", testNow); err != nil {
		t.Fatalf("SwitchOff again: %v", err)
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("a second SwitchOff emitted %d events, want 0", len(got))
	}
}

func TestSwitchOff_NeedsAReason(t *testing.T) {
	t.Parallel()
	m := newMembership(t)
	_ = m.PullEvents()
	for _, blank := range []string{"", "  ", "\t\n"} {
		if err := m.SwitchOff(blank, testNow); !errors.Is(err, membership.ErrInvalid) {
			t.Errorf("SwitchOff(%q) = %v, want ErrInvalid", blank, err)
		}
	}
	if m.Status() != membership.StatusActive {
		t.Errorf("Status = %v, want StatusActive", m.Status())
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("a refused SwitchOff emitted %d events", len(got))
	}
}

func TestSwitchOff_LeftIsRefused(t *testing.T) {
	t.Parallel()
	m := leftMember(t)
	if err := m.SwitchOff("on leave", testNow); !errors.Is(err, membership.ErrLeft) {
		t.Fatalf("SwitchOff on a leaver = %v, want ErrLeft", err)
	}
	if m.Status() != membership.StatusLeft || len(m.PullEvents()) != 0 {
		t.Errorf("a refused SwitchOff changed the leaver: %v", m.Status())
	}
}

func TestActivate_InactiveBecomesActive(t *testing.T) {
	t.Parallel()
	m := switchedOff(t)

	if err := m.Activate("", testNow); err != nil {
		t.Fatalf("Activate without a reason: %v", err)
	}
	if m.Status() != membership.StatusActive {
		t.Errorf("Status = %v, want StatusActive", m.Status())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev, ok := events[0].(membership.ActivatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want ActivatedEvent", events[0])
	}
	if ev.Reason != "" || ev.MembershipID != m.ID() || ev.PersonID != m.PersonID() || ev.TenantID != m.TenantID() || !ev.At.Equal(testNow) {
		t.Errorf("event = %#v", ev)
	}

	if err := m.Activate("again", testNow); err != nil {
		t.Fatalf("Activate an active member: %v", err)
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("Activate on an active member emitted %d events, want 0", len(got))
	}

	withReason := switchedOff(t)
	if err := withReason.Activate("  back from leave  ", testNow); err != nil {
		t.Fatalf("Activate with a reason: %v", err)
	}
	if ev := withReason.PullEvents()[0].(membership.ActivatedEvent); ev.Reason != "back from leave" {
		t.Errorf("reason = %q, want it trimmed", ev.Reason)
	}
}

func TestActivate_LeftIsRefused(t *testing.T) {
	t.Parallel()
	m := leftMember(t)
	if err := m.Activate("", testNow); !errors.Is(err, membership.ErrLeft) {
		t.Fatalf("Activate on a leaver = %v, want ErrLeft", err)
	}
	if m.Status() != membership.StatusLeft || len(m.PullEvents()) != 0 {
		t.Errorf("a refused Activate changed the leaver: %v", m.Status())
	}
}

func TestMarkLeft_FromActiveAndFromInactive(t *testing.T) {
	t.Parallel()
	plan := membership.HandoverPlan{ID: "0190a000-0000-7000-8000-0000000000cc", To: membership.HandoverToManager, Reason: "Left the company: job change"}
	for name, m := range map[string]*membership.Membership{"active": func() *membership.Membership {
		m := newMembership(t)
		_ = m.PullEvents()
		return m
	}(), "inactive": switchedOff(t)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := m.MarkLeft("  job change  ", plan, testNow); err != nil {
				t.Fatalf("MarkLeft: %v", err)
			}
			if m.Status() != membership.StatusLeft {
				t.Errorf("Status = %v, want StatusLeft", m.Status())
			}
			if !m.LeftAt().Equal(testNow) {
				t.Errorf("LeftAt = %v, want %v", m.LeftAt(), testNow)
			}
			events := m.PullEvents()
			if len(events) != 1 {
				t.Fatalf("events = %d, want 1", len(events))
			}
			ev, ok := events[0].(membership.LeftEvent)
			if !ok {
				t.Fatalf("event[0] = %T, want LeftEvent", events[0])
			}
			if ev.Reason != "job change" || ev.Handover.ID != plan.ID || ev.Handover.To != plan.To || ev.Handover.Reason != plan.Reason || ev.MembershipID != m.ID() || !ev.At.Equal(testNow) {
				t.Errorf("event = %#v, want the trimmed reason and the plan", ev)
			}
		})
	}
}

func TestMarkLeft_AgainIsANoOp(t *testing.T) {
	t.Parallel()
	m := leftMember(t)
	if err := m.MarkLeft("repeat", membership.HandoverPlan{}, testNow.Add(time.Hour)); err != nil {
		t.Fatalf("MarkLeft again: %v", err)
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("a second MarkLeft emitted %d events, want 0", len(got))
	}
	if !m.LeftAt().Equal(testNow) {
		t.Errorf("LeftAt = %v, want the first departure %v", m.LeftAt(), testNow)
	}
}

func TestMarkLeft_NeedsAReason(t *testing.T) {
	t.Parallel()
	m := newMembership(t)
	_ = m.PullEvents()
	if err := m.MarkLeft("  ", membership.HandoverPlan{}, testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("MarkLeft with a blank reason = %v, want ErrInvalid", err)
	}
	if err := m.MarkLeft("left\u202etomorrow", membership.HandoverPlan{}, testNow); !errors.Is(err, humantext.ErrInvalidCharacters) {
		t.Fatalf("MarkLeft with a direction override in the reason = %v, want ErrInvalidCharacters", err)
	}
	if m.Status() != membership.StatusActive || len(m.PullEvents()) != 0 {
		t.Errorf("a refused MarkLeft changed the member: %v", m.Status())
	}
}

func TestReactivate_OnlyFromLeft(t *testing.T) {
	t.Parallel()
	m := leftMember(t)
	if err := m.Reactivate(testNow); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	if m.Status() != membership.StatusActive {
		t.Errorf("Status = %v, want StatusActive", m.Status())
	}
	if !m.LeftAt().IsZero() {
		t.Errorf("LeftAt should clear on reactivation, got %v", m.LeftAt())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if _, ok := events[0].(membership.ReactivatedEvent); !ok {
		t.Errorf("event[0] = %T, want ReactivatedEvent", events[0])
	}

	if err := m.Reactivate(testNow); err != nil {
		t.Fatalf("Reactivate an active member: %v", err)
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("Reactivate on an active member emitted %d events, want 0", len(got))
	}

	inactive := switchedOff(t)
	if err := inactive.Reactivate(testNow); !errors.Is(err, membership.ErrNotLeft) {
		t.Fatalf("Reactivate on a switched-off member = %v, want ErrNotLeft", err)
	}
	if inactive.Status() != membership.StatusInactive || len(inactive.PullEvents()) != 0 {
		t.Errorf("a refused Reactivate changed the member: %v", inactive.Status())
	}
}

// LVR-I2: the reason has a stated limit in characters (not bytes), so a reason in a non-Latin
// script is measured the way PostgreSQL measures the column it lands in, and one over the limit is
// refused with the field's own code before anything changes. One rule serves every transition that
// takes a reason.
func TestReasonMaxChars(t *testing.T) {
	t.Parallel()
	over := strings.Repeat("क", membership.ReasonMaxChars+1)
	at := strings.Repeat("क", membership.ReasonMaxChars) // 1500 bytes, 500 characters
	cases := []struct {
		name  string
		start func(t *testing.T) *membership.Membership
		run   func(m *membership.Membership, reason string) error
		want  membership.Status
	}{
		{"switch off", newMembership, func(m *membership.Membership, r string) error { return m.SwitchOff(r, testNow) }, membership.StatusActive},
		{"activate", switchedOff, func(m *membership.Membership, r string) error { return m.Activate(r, testNow) }, membership.StatusInactive},
		{"mark left", newMembership, func(m *membership.Membership, r string) error {
			return m.MarkLeft(r, membership.HandoverPlan{}, testNow)
		}, membership.StatusActive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := tc.start(t)
			err := tc.run(m, over)
			te, ok := textlimit.Of(err)
			if !ok || te.Code() != "reason_too_long" || m.Status() != tc.want {
				t.Fatalf("over the limit: err = %v, status %v", err, m.Status())
			}
			if err := tc.run(m, at); err != nil {
				t.Fatalf("at the limit: %v", err)
			}
		})
	}
}

// ----- Re-hydration --------------------------------------------------------

func TestUnmarshalFromDB_DoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	m := membership.UnmarshalFromDB(membership.Snapshot{
		ID:       newMembershipID(t),
		PersonID: newPersonID(t),
		TenantID: newTenantID(t),
		Status:   membership.StatusActive,
		JoinedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if m == nil {
		t.Fatal("UnmarshalFromDB returned nil")
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("re-hydration emitted %d events, want 0", len(got))
	}
}

// ----- Helpers -------------------------------------------------------------

func newMembership(t *testing.T) *membership.Membership {
	t.Helper()
	m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("newMembership: %v", err)
	}
	return m
}

func TestMembership_CanonicalIDs(t *testing.T) {
	t.Parallel()
	const raw = "0190A000-0000-7000-8000-0000000000AA"
	got, err := membership.ParseID("urn:uuid:" + raw)
	if err != nil || got != memberid.ID(strings.ToLower(raw)) {
		t.Fatalf("ParseID = %q, %v", got, err)
	}
	if _, err := membership.ParseID("nope"); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("non-UUID: %v", err)
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID("0190a000-0000-7000-8000-000000000001"),
		PersonID: "0190a000-0000-7000-8000-000000000002", TenantID: "0190a000-0000-7000-8000-000000000003", Status: membership.StatusActive})
	if err := m.AssignManager(memberid.ID(strings.ToUpper(string(m.ID()))), testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("uppercase self-manager must be rejected: %v", err)
	}
	rid := "0190a000-0000-7000-8000-0000000000bb"
	for _, spelling := range []string{rid, strings.ToUpper(rid)} {
		if err := m.AssignRole(role.ID(spelling), testNow); err != nil {
			t.Fatalf("AssignRole(%q): %v", spelling, err)
		}
	}
	if got := m.RoleAssignments(); len(got) != 1 || got[0] != role.ID(rid) {
		t.Fatalf("assignments = %v, want one canonical id", got)
	}
	if n := len(m.PullEvents()); n != 1 {
		t.Fatalf("events = %d, want 1 (spelling must not defeat dedup)", n)
	}
}

// The registered fact names who made the member (the audit chain the aggregate already holds): the
// notifications subscriber must not tell a manager of a report they added themselves.
func TestRegistered_CarriesWhoCreatedTheMember(t *testing.T) {
	t.Parallel()

	by := newMembershipID(t)
	m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), by, testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if reg := m.PullEvents()[0].(membership.Registered); reg.CreatedBy != by {
		t.Errorf("New: Registered.CreatedBy = %q, want %q", reg.CreatedBy, by)
	}

	in := importedInput(t)
	in.CreatedBy = by
	imp, err := membership.NewImported(in, testNow)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	if reg := imp.PullEvents()[0].(membership.Registered); reg.CreatedBy != by {
		t.Errorf("NewImported: Registered.CreatedBy = %q, want %q", reg.CreatedBy, by)
	}

	sys, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("New (system): %v", err)
	}
	if reg := sys.PullEvents()[0].(membership.Registered); !reg.CreatedBy.IsZero() {
		t.Errorf("system path: Registered.CreatedBy = %q, want zero", reg.CreatedBy)
	}
}

// freshMembership builds a brand-new Active Membership and drains the
// Registered event so per-test event assertions start from a clean slate.
func freshMembership(t *testing.T) *membership.Membership {
	t.Helper()
	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		person.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(""),
		testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	_ = m.PullEvents()
	return m
}

// ----- AssignRole / RevokeRole ----------------------------------------------

func TestAssignRole_AddsAndEmits(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	rid := role.ID(ids.NewV7().String())
	if err := m.AssignRole(rid, testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	got := m.RoleAssignments()
	if len(got) != 1 || got[0] != rid {
		t.Fatalf("RoleAssignments: %v", got)
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(membership.RoleAssignedEvent)
	if !ok {
		t.Fatalf("event type: %T", events[0])
	}
	if ev.RoleID != rid {
		t.Fatalf("event RoleID: %v", ev.RoleID)
	}
}

func TestAssignRole_Idempotent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	rid := role.ID(ids.NewV7().String())
	_ = m.AssignRole(rid, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()
	if err := m.AssignRole(rid, testNow); err != nil {
		t.Fatalf("dup AssignRole: %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("dup AssignRole emitted %d events", len(events))
	}
	if got := m.RoleAssignments(); len(got) != 1 {
		t.Fatalf("RoleAssignments after dup: %v (want 1)", got)
	}
}

func TestAssignRole_RejectsZeroID(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	if err := m.AssignRole(role.ID(""), testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

func TestRevokeRole_RemovesAndEmits(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	rid := role.ID(ids.NewV7().String())
	_ = m.AssignRole(rid, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()

	if err := m.RevokeRole(rid, testNow); err != nil {
		t.Fatalf("RevokeRole: %v", err)
	}
	if got := m.RoleAssignments(); len(got) != 0 {
		t.Fatalf("RoleAssignments still has %d entries", len(got))
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	if _, ok := events[0].(membership.RoleRevokedEvent); !ok {
		t.Fatalf("event type: %T", events[0])
	}
}

func TestRevokeRole_NotPresentNoEvent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	rid := role.ID(ids.NewV7().String())
	if err := m.RevokeRole(rid, testNow); err != nil {
		t.Fatalf("RevokeRole missing: %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("revoke-missing emitted %d events", len(events))
	}
}

func TestRoleAssignments_DefensiveCopy(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	rid := role.ID(ids.NewV7().String())
	_ = m.AssignRole(rid, testNow) // arch-test:ignore-err - test fixture setup
	got := m.RoleAssignments()
	got[0] = role.ID("mutated")
	if m.RoleAssignments()[0] == "mutated" {
		t.Fatal("mutating returned slice leaked into aggregate state")
	}
}

// ----- EffectivePermissions resolver -----------------------------------------

func TestEffectivePermissions_UnionRolesPlusGrantsMinusRevokes(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)

	// Build two roles. Manager grants View+Update; Auditor grants View only.
	managerRole, err := role.New(
		role.ID(ids.NewV7().String()), m.TenantID(),
		"Manager", false, role.HierarchyLevelDefault, false,
		testNow,
	)
	if err != nil {
		t.Fatalf("Manager role: %v", err)
	}
	_ = managerRole.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Users.View), testNow)   // arch-test:ignore-err - test fixture setup
	_ = managerRole.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Users.Update), testNow) // arch-test:ignore-err - test fixture setup

	auditorRole, err := role.New(
		role.ID(ids.NewV7().String()), m.TenantID(),
		"Auditor", false, 60, false,
		testNow,
	)
	if err != nil {
		t.Fatalf("Auditor role: %v", err)
	}
	_ = auditorRole.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Users.View), testNow) // arch-test:ignore-err - test fixture setup

	// Membership overlay: grant Unlock, revoke Update.
	_ = m.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Users.Unlock), time.Time{}, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.RevokePermission(permission.FromConstant(permission.IdentityPermissions.Users.Update), testNow)             // arch-test:ignore-err - test fixture setup

	got := m.EffectivePermissions([]*role.Role{managerRole, auditorRole}, testNow)
	gotSet := map[string]bool{}
	for _, p := range got {
		gotSet[p.Name()] = true
	}

	if !gotSet["identity.users.view"] {
		t.Fatal("union missing View (granted by both roles)")
	}
	if !gotSet["identity.users.unlock"] {
		t.Fatal("union missing overlay-granted Unlock")
	}
	if gotSet["identity.users.update"] {
		t.Fatal("union should NOT include overlay-revoked Update")
	}
}

func TestEffectivePermissions_NoRolesEqualsOverlayOnly(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.View)
	_ = m.GrantPermission(p, time.Time{}, testNow) // arch-test:ignore-err - test fixture setup

	got := m.EffectivePermissions(nil, testNow)
	if len(got) != 1 || !got[0].Equal(p) {
		t.Fatalf("got %+v want overlay-only [View]", got)
	}
}

func TestEffectivePermissions_RevokeWinsOverRoleGrant(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	r, err := role.New(role.ID(ids.NewV7().String()), m.TenantID(), "Sales", false, 50, false, testNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	view := permission.FromConstant(permission.IdentityPermissions.Users.View)
	_ = r.GrantPermission(view, testNow)  // arch-test:ignore-err - test fixture setup
	_ = m.RevokePermission(view, testNow) // overlay revoke beats role grant // arch-test:ignore-err - test fixture setup

	got := m.EffectivePermissions([]*role.Role{r}, testNow)
	for _, p := range got {
		if p.Equal(view) {
			t.Fatal("overlay revoke should suppress role grant")
		}
	}
}

// ----- Permission overlay (Granted/Revoked) ----------------------------------

func TestGrantPermission_AddsToOverlay(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	if err := m.GrantPermission(p, time.Time{}, testNow); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	got := m.GrantedPermissions()
	if len(got) != 1 || !got[0].Permission.Equal(p) {
		t.Fatalf("GrantedPermissions: %+v", got)
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	if _, ok := events[0].(membership.PermissionsUpdatedEvent); !ok {
		t.Fatalf("event type: %T", events[0])
	}
}

func TestGrantPermission_RemovesFromRevokedIfPreviouslyRevoked(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	_ = m.RevokePermission(p, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()

	if err := m.GrantPermission(p, time.Time{}, testNow); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if len(m.RevokedPermissions()) != 0 {
		t.Fatal("revoked overlay still has entry after grant")
	}
	if len(m.GrantedPermissions()) != 1 {
		t.Fatal("granted overlay missing entry after grant")
	}
}

func TestRevokePermission_RemovesFromGrantedIfPreviouslyGranted(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	_ = m.GrantPermission(p, time.Time{}, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()

	if err := m.RevokePermission(p, testNow); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(m.GrantedPermissions()) != 0 {
		t.Fatal("granted overlay still has entry after revoke")
	}
	if len(m.RevokedPermissions()) != 1 {
		t.Fatal("revoked overlay missing entry after revoke")
	}
}

func TestGrantPermission_Idempotent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	_ = m.GrantPermission(p, time.Time{}, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()
	if err := m.GrantPermission(p, time.Time{}, testNow); err != nil {
		t.Fatalf("dup Grant: %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("dup Grant emitted %d events", len(events))
	}
}

func TestRevokePermission_Idempotent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	_ = m.RevokePermission(p, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()
	if err := m.RevokePermission(p, testNow); err != nil {
		t.Fatalf("dup Revoke: %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("dup Revoke emitted %d events", len(events))
	}
}

func TestGrantPermission_RejectsNil(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	if err := m.GrantPermission(nil, time.Time{}, testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

func TestRevokePermission_RejectsNil(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	if err := m.RevokePermission(nil, testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

// ADR 0055 — time-bound overlay grants. GrantPermission accepts an
// optional expiry; the resolver filters expired entries at resolve time.
func TestGrantPermission_WithExpiresAt(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	expiresAt := time.Date(2026, 6, 23, 12, 0, 0, 0, time.UTC)

	if err := m.GrantPermission(p, expiresAt, testNow); err != nil {
		t.Fatalf("GrantPermission with expiry: %v", err)
	}
	got := m.GrantedPermissions()
	if len(got) != 1 {
		t.Fatalf("granted len = %d, want 1", len(got))
	}
	if !got[0].ExpiresAt.Equal(expiresAt) {
		t.Errorf("ExpiresAt = %v, want %v", got[0].ExpiresAt, expiresAt)
	}
}

func TestEffectivePermissions_FiltersExpiredOverrides(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	// Grant with an expiry 1 hour ago — already expired.
	expiredAt := time.Date(2026, 5, 23, 11, 0, 0, 0, time.UTC)
	now := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	_ = m.GrantPermission(p, expiredAt, testNow) // arch-test:ignore-err - test fixture setup

	got := m.EffectivePermissions(nil, now)
	for _, gp := range got {
		if gp.Equal(p) {
			t.Fatalf("expired overlay grant should be filtered out at resolve time")
		}
	}
}

func TestEffectivePermissions_KeepsUnexpiredOverrides(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	// Grant with an expiry 1 hour in the future — still active.
	expiresAt := time.Date(2026, 5, 23, 13, 0, 0, 0, time.UTC)
	now := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	_ = m.GrantPermission(p, expiresAt, testNow) // arch-test:ignore-err - test fixture setup

	got := m.EffectivePermissions(nil, now)
	if len(got) != 1 || !got[0].Equal(p) {
		t.Fatalf("unexpired overlay grant should be present; got %+v", got)
	}
}

func TestEffectivePermissions_PerpetualOverridesNeverExpire(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	// time.Time{} = perpetual per ADR 0055.
	_ = m.GrantPermission(p, time.Time{}, testNow) // arch-test:ignore-err - test fixture setup

	// Even with `now` at the heat-death-of-the-universe the grant holds.
	now := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	got := m.EffectivePermissions(nil, now)
	if len(got) != 1 || !got[0].Equal(p) {
		t.Fatalf("perpetual overlay grant should always be present; got %+v", got)
	}
}

func TestUnmarshalFromDB_OverlayRoundTrip(t *testing.T) {
	t.Parallel()
	g := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	r := permission.FromConstant(permission.IdentityPermissions.Users.Update)
	m := membership.UnmarshalFromDB(membership.Snapshot{
		ID:                 memberid.ID(ids.NewV7().String()),
		PersonID:           person.ID(ids.NewV7().String()),
		TenantID:           tenancy.ID(ids.NewV7().String()),
		Status:             membership.StatusActive,
		GrantedPermissions: []membership.GrantedOverride{{Permission: g}},
		RevokedPermissions: []*permission.Permission{r},
	})
	if got := m.GrantedPermissions(); len(got) != 1 || !got[0].Permission.Equal(g) {
		t.Fatalf("granted round-trip: %+v", got)
	}
	if got := m.RevokedPermissions(); len(got) != 1 || !got[0].Equal(r) {
		t.Fatalf("revoked round-trip: %+v", got)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("UnmarshalFromDB emitted %d events", len(events))
	}
}

// ----- Profile + manager hierarchy -------------------------------------------

func TestUpdateProfile_TransitionsAndEmits(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	if err := m.UpdateProfile("Sales Lead", "Sales", "OOO Friday", testNow); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if m.Designation() != "Sales Lead" || m.Department() != "Sales" || m.StatusMessage() != "OOO Friday" {
		t.Fatalf("fields: %q/%q/%q", m.Designation(), m.Department(), m.StatusMessage())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(membership.ProfileUpdatedEvent)
	if !ok {
		t.Fatalf("event type: %T", events[0])
	}
	if ev.Designation != "Sales Lead" || ev.Department != "Sales" || ev.StatusMessage != "OOO Friday" {
		t.Fatalf("event payload: %+v", ev)
	}
}

func TestUpdateProfile_TrimsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	_ = m.UpdateProfile("Lead", "Sales", "", testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()
	if err := m.UpdateProfile("  Lead  ", "  Sales  ", "", testNow); err != nil {
		t.Fatalf("UpdateProfile (whitespace): %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("idempotent UpdateProfile emitted %d events", len(events))
	}
}

func TestAssignManager_TransitionsAndEmits(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	mgr := memberid.ID(ids.NewV7().String())
	if err := m.AssignManager(mgr, testNow); err != nil {
		t.Fatalf("AssignManager: %v", err)
	}
	if m.ReportsTo() != mgr {
		t.Fatalf("ReportsTo: %v", m.ReportsTo())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(membership.ManagerAssignedEvent)
	if !ok {
		t.Fatalf("event type: %T", events[0])
	}
	if ev.ManagerID != mgr {
		t.Fatalf("event ManagerID: %v", ev.ManagerID)
	}
	if !ev.PreviousManager.IsZero() {
		t.Fatalf("event PreviousManager: %v (want zero)", ev.PreviousManager)
	}
}

func TestAssignManager_RejectsSelfReference(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	if err := m.AssignManager(m.ID(), testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

func TestAssignManager_ZeroIDClears(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	prev := memberid.ID(ids.NewV7().String())
	_ = m.AssignManager(prev, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()
	if err := m.AssignManager(memberid.ID(""), testNow); err != nil {
		t.Fatalf("clear manager: %v", err)
	}
	if !m.ReportsTo().IsZero() {
		t.Fatalf("ReportsTo not cleared: %v", m.ReportsTo())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(membership.ManagerRemovedEvent)
	if !ok {
		t.Fatalf("event type: %T (want ManagerRemovedEvent)", events[0])
	}
	if ev.PreviousManager != prev {
		t.Fatalf("event PreviousManager: %v want %v", ev.PreviousManager, prev)
	}
}

// RemoveManager is the semantic-clear counterpart of AssignManager —
// callers reading "remove the manager" shouldn't have to spell that
// as "assign the zero ID." Mirrors the .NET LeadKart MembershipManager
// remove command shape per messaging.md "Identity event vocabulary."
func TestRemoveManager_ClearsReportsTo_AndEmitsManagerRemovedEvent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	prev := memberid.ID(ids.NewV7().String())
	_ = m.AssignManager(prev, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()

	if err := m.RemoveManager(testNow); err != nil {
		t.Fatalf("RemoveManager: %v", err)
	}
	if !m.ReportsTo().IsZero() {
		t.Fatalf("ReportsTo not cleared: %v", m.ReportsTo())
	}
	events := m.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(membership.ManagerRemovedEvent)
	if !ok {
		t.Fatalf("event type: %T (want ManagerRemovedEvent)", events[0])
	}
	if ev.PreviousManager != prev {
		t.Fatalf("event PreviousManager: %v want %v", ev.PreviousManager, prev)
	}
}

func TestRemoveManager_NoOp_WhenNoManagerSet(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	// Fresh membership has no manager. RemoveManager must succeed
	// silently and emit no event (idempotent like AssignManager).
	if err := m.RemoveManager(testNow); err != nil {
		t.Fatalf("RemoveManager on cleared: %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("RemoveManager on cleared emitted %d events", len(events))
	}
}

func TestAssignManager_Idempotent(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	mgr := memberid.ID(ids.NewV7().String())
	_ = m.AssignManager(mgr, testNow) // arch-test:ignore-err - test fixture setup
	_ = m.PullEvents()
	if err := m.AssignManager(mgr, testNow); err != nil {
		t.Fatalf("dup AssignManager: %v", err)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("dup AssignManager emitted %d events", len(events))
	}
}

func TestUnmarshalFromDB_ProfileAndManagerRoundTrip(t *testing.T) {
	t.Parallel()
	mgr := memberid.ID(ids.NewV7().String())
	m := membership.UnmarshalFromDB(membership.Snapshot{
		ID:            memberid.ID(ids.NewV7().String()),
		PersonID:      person.ID(ids.NewV7().String()),
		TenantID:      tenancy.ID(ids.NewV7().String()),
		Status:        membership.StatusActive,
		Designation:   "Lead",
		Department:    "Sales",
		StatusMessage: "Available",
		ReportsTo:     mgr,
	})
	if m.Designation() != "Lead" || m.Department() != "Sales" || m.StatusMessage() != "Available" {
		t.Fatalf("profile: %q/%q/%q", m.Designation(), m.Department(), m.StatusMessage())
	}
	if m.ReportsTo() != mgr {
		t.Fatalf("ReportsTo round-trip: %v", m.ReportsTo())
	}
}

func TestUnmarshalFromDB_RoleAssignmentsRoundTrip(t *testing.T) {
	t.Parallel()
	rid := role.ID(ids.NewV7().String())
	m := membership.UnmarshalFromDB(membership.Snapshot{
		ID:              memberid.ID(ids.NewV7().String()),
		PersonID:        person.ID(ids.NewV7().String()),
		TenantID:        tenancy.ID(ids.NewV7().String()),
		Status:          membership.StatusActive,
		RoleAssignments: []role.ID{rid},
	})
	got := m.RoleAssignments()
	if len(got) != 1 || got[0] != rid {
		t.Fatalf("round-trip: %v", got)
	}
	if events := m.PullEvents(); len(events) != 0 {
		t.Fatalf("UnmarshalFromDB emitted %d events", len(events))
	}
}

func TestParseID_IsTheCanonicalFormOrErrInvalid(t *testing.T) {
	t.Parallel()
	got, err := membership.ParseID("0190A000-0000-7000-8000-00000000000A")
	if err != nil || got != memberid.ID("0190a000-0000-7000-8000-00000000000a") {
		t.Fatalf("ParseID(upper) = %q, %v", got, err)
	}
	for _, bad := range []string{"", " 0190a000-0000-7000-8000-00000000000a", "0190a000-0000-7000-8000-00000000000a\n", "0190a000-0000-7000-8000-00000000000a ", "00000000-0000-0000-0000-000000000000", "nope"} {
		if _, err := membership.ParseID(bad); !errors.Is(err, membership.ErrInvalid) {
			t.Errorf("ParseID(%q) err = %v, want membership.ErrInvalid", bad, err)
		}
	}
}

func TestAssignRevokeRole_BadRoleIDWrapsExactlyMembershipErrInvalid(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	for name, err := range map[string]error{
		"assign": m.AssignRole(role.ID("not-a-uuid"), testNow),
		"revoke": m.RevokeRole(role.ID("not-a-uuid"), testNow),
	} {
		if !errors.Is(err, membership.ErrInvalid) {
			t.Errorf("%s: %v does not wrap membership.ErrInvalid", name, err)
		}
		if errors.Is(err, role.ErrInvalid) {
			t.Errorf("%s: %v also wraps role.ErrInvalid (two sentinels)", name, err)
		}
	}
}

// TestReplacePermissionOverrides_WritesExactlyWhatWasDecided: the aggregate
// recomputes no liveness. An entry whose expiry has already passed at `now` is
// still written with that expiry (never turned into a permanent grant), and a
// duplicate name keeps its first entry.
func TestReplacePermissionOverrides_WritesExactlyWhatWasDecided(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	x := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Assign)
	y := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read)
	z := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Manage)
	past := testNow.Add(-time.Hour)
	week := testNow.Add(7 * 24 * time.Hour)
	if err := m.ReplacePermissionOverrides([]membership.GrantedOverride{
		{Permission: x, ExpiresAt: past}, {Permission: x, ExpiresAt: week}, {Permission: y}, {},
	}, []*permission.Permission{z, nil}, testNow); err != nil {
		t.Fatalf("ReplacePermissionOverrides: %v", err)
	}
	got := m.GrantedPermissions()
	if len(got) != 2 || !got[0].ExpiresAt.Equal(past) || !got[1].ExpiresAt.IsZero() {
		t.Fatalf("grants = %+v, want [x@past, y@permanent]", got)
	}
	if len(m.RevokedPermissions()) != 1 {
		t.Fatalf("revoked = %v", m.RevokedPermissions())
	}
	if ev := m.PullEvents(); len(ev) != 1 {
		t.Fatalf("events = %d, want 1 PermissionsUpdated", len(ev))
	}
}

// TestReplacePermissionOverrides_RevokedNamesAreDeduped: a revoked name listed
// twice is stored once (the primary key would otherwise reject the second row).
func TestReplacePermissionOverrides_RevokedNamesAreDeduped(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	x := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Assign)
	if err := m.ReplacePermissionOverrides(nil, []*permission.Permission{x, x, nil, x}, testNow); err != nil {
		t.Fatalf("ReplacePermissionOverrides: %v", err)
	}
	if got := m.RevokedPermissions(); len(got) != 1 {
		t.Fatalf("revoked = %v, want one entry", got)
	}
}

// TestReplacePermissionOverrides_NameInBothListsIsInvalid: a name that is both
// granted and revoked is contradictory input; nothing changes.
func TestReplacePermissionOverrides_NameInBothListsIsInvalid(t *testing.T) {
	t.Parallel()
	m := freshMembership(t)
	x := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Assign)
	y := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read)
	if err := m.ReplacePermissionOverrides([]membership.GrantedOverride{{Permission: x}}, nil, testNow); err != nil {
		t.Fatalf("seed grant: %v", err)
	}
	m.PullEvents()
	err := m.ReplacePermissionOverrides([]membership.GrantedOverride{{Permission: x}, {Permission: y}}, []*permission.Permission{y}, testNow)
	if !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("err = %v, want membership.ErrInvalid", err)
	}
	if got := m.GrantedPermissions(); len(got) != 1 || got[0].Permission != x {
		t.Errorf("grants changed by a refused replace: %+v", got)
	}
	if ev := m.PullEvents(); len(ev) != 0 {
		t.Errorf("a refused replace recorded %d events", len(ev))
	}
}

var rlo = string(rune(0x202e))

func TestUpdateProfile_RefusesChangedFieldsWithDirectionOverrideButAcceptsUnchangedLegacyOnes(t *testing.T) {
	t.Parallel()
	legacy := membership.UnmarshalFromDB(membership.Snapshot{
		ID: memberid.ID("0190a000-0000-7000-8000-000000000001"), PersonID: "0190a000-0000-7000-8000-000000000002",
		TenantID: "0190a000-0000-7000-8000-000000000003", Status: membership.StatusActive,
		Designation: "Head" + rlo + "Sales", Department: "Sales", StatusMessage: "ok",
	})
	// Re-sending the stored legacy designation unchanged is accepted.
	if err := legacy.UpdateProfile("Head"+rlo+"Sales", "Sales", "ok", testNow); err != nil {
		t.Fatalf("unchanged legacy designation must be accepted: %v", err)
	}
	for _, c := range []struct{ field, d, dep, sm string }{
		{"designation", "Head" + rlo + "Sales2", "Sales", "ok"},
		{"department", "Head" + rlo + "Sales", "Sa\x00les", "ok"},
		{"status_message", "Head" + rlo + "Sales", "Sales", "in a\nmeeting"},
	} {
		err := legacy.UpdateProfile(c.d, c.dep, c.sm, testNow)
		var he *humantext.Error
		if !errors.Is(err, membership.ErrInvalid) || !errors.As(err, &he) || he.Field != c.field {
			t.Errorf("%s: err = %v, want membership.ErrInvalid + humantext.Error", c.field, err)
		}
	}
	if legacy.Department() != "Sales" || legacy.StatusMessage() != "ok" {
		t.Fatal("a refused update must change nothing")
	}
}

func TestTransitions_RefuseAReasonWithControlCharacters(t *testing.T) {
	t.Parallel()
	reason := "left" + rlo + "company"
	for name, run := range map[string]func(m *membership.Membership) error{
		"switch off": func(m *membership.Membership) error { return m.SwitchOff(reason, testNow) },
		"mark left":  func(m *membership.Membership) error { return m.MarkLeft(reason, membership.HandoverPlan{}, testNow) },
		"activate": func(m *membership.Membership) error {
			if err := m.SwitchOff("on leave", testNow); err != nil {
				t.Fatal(err)
			}
			return m.Activate(reason, testNow)
		},
	} {
		err := run(newMembership(t))
		var he *humantext.Error
		if !errors.Is(err, membership.ErrInvalid) || !errors.As(err, &he) || he.Field != "reason" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// ADR 0079 amendment, goal 5: a company's email change moves only its membership to the person
// with the new address; the person it leaves keeps every other company.
func TestMoveToPerson_MovesOnlyThisMembershipAndRecordsHow(t *testing.T) {
	t.Parallel()
	from, to, admin := newPersonID(t), newPersonID(t), newPersonID(t)
	m, err := membership.New(newMembershipID(t), from, newTenantID(t), "", testNow)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.PullEvents()
	how := membership.EmailMove{OldEmail: "old@x.test", NewEmail: "new@x.test", By: admin, RequestID: "req"}
	if err := m.MoveToPerson(to, how, testNow); err != nil {
		t.Fatalf("MoveToPerson: %v", err)
	}
	if m.PersonID() != to {
		t.Fatalf("person %v, want %v", m.PersonID(), to)
	}
	evs := m.PullEvents()
	ev, ok := evs[0].(membership.MovedToPersonEvent)
	if len(evs) != 1 || !ok || ev.FromPersonID != from || ev.ToPersonID != to || ev.OldEmail != "old@x.test" ||
		ev.NewEmail != "new@x.test" || ev.By != admin || ev.RequestID != "req" || ev.TenantID != m.TenantID() {
		t.Fatalf("events %#v", evs)
	}
}

func TestMoveToPerson_Refusals(t *testing.T) {
	t.Parallel()
	how := membership.EmailMove{OldEmail: "o@x.test", NewEmail: "n@x.test", By: newPersonID(t)}
	fresh := func() *membership.Membership {
		m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), "", testNow)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := fresh()
	for name, err := range map[string]error{
		"no person":      fresh().MoveToPerson("", how, testNow),
		"the same":       m.MoveToPerson(m.PersonID(), how, testNow),
		"no author":      fresh().MoveToPerson(newPersonID(t), membership.EmailMove{OldEmail: "o", NewEmail: "n"}, testNow),
		"no old address": fresh().MoveToPerson(newPersonID(t), membership.EmailMove{NewEmail: "n", By: how.By}, testNow),
	} {
		if !errors.Is(err, membership.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	left := fresh()
	if err := left.MarkLeft("gone", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := left.MoveToPerson(newPersonID(t), how, testNow); !errors.Is(err, membership.ErrLeft) {
		t.Errorf("left: %v, want ErrLeft", err)
	}
}

// designation and department are capped at 120 and the status message at 280, in
// UTF-8 BYTES (the unit of every other identity name rule), measured after trimming.
func TestUpdateProfile_FieldsAreCappedAfterTrimming(t *testing.T) {
	t.Parallel()
	cases := []struct {
		field string
		max   int
		set   func(*membership.Membership, string) error
	}{
		{"designation", 120, func(m *membership.Membership, v string) error { return m.UpdateProfile(v, "", "", testNow) }},
		{"department", 120, func(m *membership.Membership, v string) error { return m.UpdateProfile("", v, "", testNow) }},
		{"status_message", 280, func(m *membership.Membership, v string) error { return m.UpdateProfile("", "", v, testNow) }},
	}
	for _, c := range cases {
		t.Run(c.field, func(t *testing.T) {
			t.Parallel()
			m := newMembership(t)
			if err := c.set(m, "  "+strings.Repeat("a", c.max)+"  "); err != nil {
				t.Fatalf("%d characters padded with spaces was refused: %v", c.max, err)
			}
			err := c.set(m, strings.Repeat("a", c.max+1))
			var he *humantext.Error
			if !errors.Is(err, membership.ErrInvalid) || !errors.As(err, &he) || he.Field != c.field || he.WireCode() != "too_long" {
				t.Fatalf("%d characters: err = %v, want ErrInvalid + too_long on %s", c.max+1, err, c.field)
			}
			// characters, not bytes: the cap's worth of 3-byte Devanagari letters is accepted
			if err := c.set(m, strings.Repeat("अ", c.max)); err != nil {
				t.Errorf("%d Devanagari characters (%d bytes) was refused: %v", c.max, 3*c.max, err)
			}
			if err := c.set(m, strings.Repeat("अ", c.max+1)); !errors.Is(err, membership.ErrInvalid) {
				t.Errorf("%d Devanagari characters was accepted", c.max+1)
			}
		})
	}
}

// A stored value over the cap (saved before it existed) is accepted when re-sent
// unchanged, and never blocks an edit of another field.
func TestUpdateProfile_AnUnchangedOverlongStoredValueStaysAccepted(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("d", 200)
	legacy := membership.UnmarshalFromDB(membership.Snapshot{
		ID: memberid.ID("0190a000-0000-7000-8000-000000000001"), PersonID: "0190a000-0000-7000-8000-000000000002",
		TenantID: "0190a000-0000-7000-8000-000000000003", Status: membership.StatusActive,
		Designation: long, Department: "Sales", StatusMessage: "ok",
	})
	if err := legacy.UpdateProfile(long, "Sales", "ok", testNow); err != nil {
		t.Fatalf("re-sending the stored overlong designation: %v", err)
	}
	if err := legacy.UpdateProfile(long, "Marketing", "ok", testNow); err != nil {
		t.Fatalf("editing another field beside an overlong stored one: %v", err)
	}
	if err := legacy.UpdateProfile(long+"x", "Marketing", "ok", testNow); !errors.Is(err, membership.ErrInvalid) {
		t.Errorf("changing the overlong value to another overlong one: err = %v, want ErrInvalid", err)
	}
}

// RefOf is the membership's ref, so a reader holding aggregates asks the same predicate.
func TestRefOf(t *testing.T) {
	t.Parallel()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: "m1", PersonID: "p1", TenantID: "t1", Status: membership.StatusInactive})
	if got := membership.RefOf(m); got != (membership.Ref{ID: "m1", TenantID: "t1", Status: membership.StatusInactive}) {
		t.Fatalf("RefOf = %+v", got)
	}
}
