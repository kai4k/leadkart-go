package membership_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func newMembershipID(t *testing.T) membership.ID {
	t.Helper()
	return membership.ID(ids.NewV7().String())
}

func newPersonID(t *testing.T) person.ID {
	t.Helper()
	return person.ID(ids.NewV7().String())
}

func newTenantID(t *testing.T) tenant.ID {
	t.Helper()
	return tenant.ID(ids.NewV7().String())
}

// ----- Factory: New ---------------------------------------------------------

func TestNewMembership_AcceptsValid_StartsActive(t *testing.T) {
	t.Parallel()

	id := newMembershipID(t)
	pid := newPersonID(t)
	tid := newTenantID(t)

	m, err := membership.New(id, pid, tid, membership.ID(""), testNow)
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
	m, err := membership.New(id, pid, tid, membership.ID(""), testNow)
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

	manual, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), membership.ID(""), testNow)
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
		id   membership.ID
		pid  person.ID
		tid  tenant.ID
	}{
		{"zero id", membership.ID(""), newPersonID(t), newTenantID(t)},
		{"zero personID", newMembershipID(t), person.ID(""), newTenantID(t)},
		{"zero tenantID", newMembershipID(t), newPersonID(t), tenant.ID("")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := membership.New(tc.id, tc.pid, tc.tid, membership.ID(""), testNow)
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
	m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), membership.ID(""), testNow)
	if err != nil {
		t.Fatalf("newMembership: %v", err)
	}
	return m
}

func TestMembership_CanonicalIDs(t *testing.T) {
	t.Parallel()
	const raw = "0190A000-0000-7000-8000-0000000000AA"
	got, err := membership.ParseID("urn:uuid:" + raw)
	if err != nil || got != membership.ID(strings.ToLower(raw)) {
		t.Fatalf("ParseID = %q, %v", got, err)
	}
	if _, err := membership.ParseID("nope"); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("non-UUID: %v", err)
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID("0190a000-0000-7000-8000-000000000001"),
		PersonID: "0190a000-0000-7000-8000-000000000002", TenantID: "0190a000-0000-7000-8000-000000000003", Status: membership.StatusActive})
	if err := m.AssignManager(membership.ID(strings.ToUpper(string(m.ID()))), testNow); !errors.Is(err, membership.ErrInvalid) {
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

	sys, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), membership.ID(""), testNow)
	if err != nil {
		t.Fatalf("New (system): %v", err)
	}
	if reg := sys.PullEvents()[0].(membership.Registered); !reg.CreatedBy.IsZero() {
		t.Errorf("system path: Registered.CreatedBy = %q, want zero", reg.CreatedBy)
	}
}
