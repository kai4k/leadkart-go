package membership_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// The member's mobile is the Indian mobile rule of lead phones (common/phone.ParseIndianMobile): what a
// person types is stored as +91 and ten digits starting 6 to 9; "" is no mobile.
func TestParseMobile_NormalisesAnIndianMobile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ raw, want string }{
		{"9829012345", "+919829012345"},
		{" +91 98290-12345 ", "+919829012345"},
		{"098290 12345", "+919829012345"},
		{"0091 9829012345", "+919829012345"},
		{"+916000000000", "+916000000000"},
		{"", ""},
		{"   ", ""},
	} {
		got, err := membership.ParseMobile(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("ParseMobile(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestParseMobile_RefusesWhatIsNoIndianMobile(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"12345", "0141 2345678", "+14155551234", "5829012345", "98290123456", "98290a2345", "+91 58290 12345"} {
		_, err := membership.ParseMobile(raw)
		if !errors.Is(err, membership.ErrMobileInvalid) || !errors.Is(err, membership.ErrInvalid) {
			t.Errorf("ParseMobile(%q) = %v, want ErrMobileInvalid (and ErrInvalid)", raw, err)
		}
	}
}

func storedMember(t *testing.T) *membership.Membership {
	t.Helper()
	return membership.UnmarshalFromDB(membership.Snapshot{
		ID: newMembershipID(t), PersonID: newPersonID(t), TenantID: newTenantID(t), Status: membership.StatusActive,
		JoinedAt: testNow, Designation: "Rep",
	})
}

func profileUpdate(t *testing.T, m *membership.Membership) membership.ProfileUpdatedEvent {
	t.Helper()
	evs := m.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %#v, want one profile update", evs)
	}
	ev, ok := evs[0].(membership.ProfileUpdatedEvent)
	if !ok {
		t.Fatalf("event = %#v, want a profile update", evs[0])
	}
	return ev
}

// An admin-set number (ChangeMobile: the Administrator tier, a super user, an operator in the company) is
// stored as admin-set and the profile update says the mobile changed and an admin set it: only such a number
// may give the member the imported customers waiting on it (lane OW round 1, review I-2).
func TestChangeMobile_AnAdminSetNumberSaysSo(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("98290 12345", testNow); err != nil {
		t.Fatalf("ChangeMobile: %v", err)
	}
	if m.Mobile() != "+919829012345" || !m.MobileSetByAdmin() {
		t.Fatalf("Mobile() = %q, MobileSetByAdmin() = %v", m.Mobile(), m.MobileSetByAdmin())
	}
	ev := profileUpdate(t, m)
	if !ev.MobileChanged || !ev.MobileSetByAdmin || ev.Designation != "Rep" || ev.MembershipID != m.ID() {
		t.Fatalf("event = %#v", ev)
	}
}

// A member setting their own number (ChangeOwnMobile, below the Administrator tier) keeps it, but it is no
// admin-set number: the update says the mobile changed and nobody vetted it, so it moves nothing.
func TestChangeOwnMobile_IsNoAdminSetNumber(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeOwnMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	if m.Mobile() != "+919829012345" || m.MobileSetByAdmin() {
		t.Fatalf("Mobile() = %q, MobileSetByAdmin() = %v; want the number kept, not admin-set", m.Mobile(), m.MobileSetByAdmin())
	}
	if ev := profileUpdate(t, m); !ev.MobileChanged || ev.MobileSetByAdmin {
		t.Fatalf("event = %#v, want changed, not admin-set", ev)
	}
}

// An admin re-saving the number the member set themself endorses it: the value is the same, the provenance
// flips to admin-set, and the update says so (review I-2).
func TestChangeMobile_AnAdminResavingTheMembersOwnNumberEndorsesIt(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeOwnMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	m.PullEvents()
	if err := m.ChangeMobile("+91 98290 12345", testNow); err != nil {
		t.Fatal(err)
	}
	if !m.MobileSetByAdmin() {
		t.Fatal("the admin's re-save did not endorse the number")
	}
	if ev := profileUpdate(t, m); !ev.MobileSetByAdmin {
		t.Fatalf("event = %#v, want admin-set", ev)
	}
}

// The member re-saving an admin-set number keeps the endorsement; a NEW number of their own drops it.
func TestChangeOwnMobile_TheSameNumberKeepsTheEndorsement_ANewOneDropsIt(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	m.PullEvents()
	if err := m.ChangeOwnMobile("98290-12345", testNow); err != nil {
		t.Fatal(err)
	}
	if !m.MobileSetByAdmin() || m.HasPendingEvents() {
		t.Fatal("the member re-saving the admin's number changed it")
	}
	if err := m.ChangeOwnMobile("9829012346", testNow); err != nil {
		t.Fatal(err)
	}
	if m.MobileSetByAdmin() {
		t.Fatal("the member's own new number kept the endorsement")
	}
	if ev := profileUpdate(t, m); ev.MobileSetByAdmin {
		t.Fatalf("event = %#v, want not admin-set", ev)
	}
}

func TestChangeMobile_SameAdminSetNumberIsNoChange(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	m.PullEvents()
	if err := m.ChangeMobile("+91 98290 12345", testNow); err != nil {
		t.Fatal(err)
	}
	if m.HasPendingEvents() {
		t.Fatal("the same number again recorded a change")
	}
}

func TestChangeMobile_ClearsWithEmpty(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	m.PullEvents()
	if err := m.ChangeMobile("", testNow); err != nil {
		t.Fatal(err)
	}
	if m.Mobile() != "" || m.MobileSetByAdmin() {
		t.Fatalf("Mobile() = %q, MobileSetByAdmin() = %v; want cleared", m.Mobile(), m.MobileSetByAdmin())
	}
	if ev := profileUpdate(t, m); !ev.MobileChanged || ev.MobileSetByAdmin {
		t.Fatalf("event = %#v, want changed, no admin-set number", ev)
	}
}

func TestChangeMobile_InvalidChangesNothing(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*membership.Membership) error{
		"admin": func(m *membership.Membership) error { return m.ChangeMobile("12345", testNow) },
		"own":   func(m *membership.Membership) error { return m.ChangeOwnMobile("12345", testNow) },
	} {
		m := storedMember(t)
		if err := change(m); !errors.Is(err, membership.ErrMobileInvalid) {
			t.Fatalf("%s: = %v, want ErrMobileInvalid", name, err)
		}
		if m.Mobile() != "" || m.HasPendingEvents() {
			t.Fatalf("%s: an invalid mobile changed the member", name)
		}
	}
}

// A profile edit and a mobile in one command are one profile update; a designation-only edit says the
// mobile did not change.
func TestChangeMobile_FoldsIntoThePendingProfileUpdate(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.UpdateProfile("Area Manager", "", "", testNow); err != nil {
		t.Fatal(err)
	}
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	ev := profileUpdate(t, m)
	if ev.Designation != "Area Manager" || !ev.MobileChanged || !ev.MobileSetByAdmin {
		t.Fatalf("event = %#v", ev)
	}
}

// A new member's mobile rides their registration (the one event the batch insert drains), never a
// second event; a member created with a number holds an admin-set one.
func TestChangeMobile_OnANewMemberRidesTheRegistration(t *testing.T) {
	t.Parallel()
	m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), "", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	if !m.OnlyRegisteredPending() || !m.MobileSetByAdmin() {
		t.Fatal("the mobile of a new member recorded more than its registration, or is not admin-set")
	}
}

// The team import is an admin's: the row's mobile is admin-set.
func TestNewImported_CarriesTheRowsMobile_AdminSet(t *testing.T) {
	t.Parallel()
	in := membership.ImportedMember{ID: newMembershipID(t), PersonID: newPersonID(t), TenantID: newTenantID(t),
		ImportID: ids.NewV7().String(), Mobile: "98290 12345"}
	m, err := membership.NewImported(in, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if m.Mobile() != "+919829012345" || !m.MobileSetByAdmin() {
		t.Fatalf("Mobile() = %q, MobileSetByAdmin() = %v", m.Mobile(), m.MobileSetByAdmin())
	}
	in.ID, in.Mobile = newMembershipID(t), ""
	if m, err = membership.NewImported(in, testNow); err != nil || m.MobileSetByAdmin() {
		t.Fatalf("a row without a mobile: %v, MobileSetByAdmin() = %v", err, m.MobileSetByAdmin())
	}
	in.ID, in.Mobile = newMembershipID(t), "12345"
	if _, err := membership.NewImported(in, testNow); !errors.Is(err, membership.ErrMobileInvalid) {
		t.Fatalf("NewImported with a bad mobile = %v, want ErrMobileInvalid", err)
	}
}

// A member who left keeps the number on record (and the index frees it), so it is readable after.
func TestMarkLeft_KeepsTheMobile(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkLeft("moved on", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatal(err)
	}
	if m.Mobile() != "+919829012345" {
		t.Fatalf("Mobile() after leaving = %q, want kept", m.Mobile())
	}
}

func TestUnmarshalFromDB_KeepsWhoSetTheMobile(t *testing.T) {
	t.Parallel()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: newMembershipID(t), Mobile: "+919829012345", MobileSetByAdmin: true})
	if !m.MobileSetByAdmin() {
		t.Fatal("the stored provenance was lost")
	}
}

// A designation-only edit says the mobile did not change: it moves no customers (review I-1).
func TestUpdateProfile_SaysTheMobileDidNotChange(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	m.PullEvents()
	if err := m.UpdateProfile("Area Manager", "", "", testNow); err != nil {
		t.Fatal(err)
	}
	if ev := profileUpdate(t, m); ev.MobileChanged || ev.MobileSetByAdmin {
		t.Fatalf("a designation-only edit = %#v, want no mobile change", ev)
	}
}
