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

// Setting a mobile on a stored member records ONE profile update carrying it (with the rest of the
// profile), so a listener reads "this member now has this mobile" from one event.
func TestChangeMobile_RecordsTheProfileUpdateWithTheMobile(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("98290 12345", testNow); err != nil {
		t.Fatalf("ChangeMobile: %v", err)
	}
	if m.Mobile() != "+919829012345" {
		t.Fatalf("Mobile() = %q", m.Mobile())
	}
	evs := m.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	ev, ok := evs[0].(membership.ProfileUpdatedEvent)
	if !ok || ev.Mobile != "+919829012345" || ev.Designation != "Rep" || ev.MembershipID != m.ID() {
		t.Fatalf("event = %#v", evs[0])
	}
}

func TestChangeMobile_SameNumberIsNoChange(t *testing.T) {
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
	if m.Mobile() != "" {
		t.Fatalf("Mobile() = %q, want cleared", m.Mobile())
	}
	evs := m.PullEvents()
	if ev, ok := evs[0].(membership.ProfileUpdatedEvent); !ok || ev.Mobile != "" {
		t.Fatalf("event = %#v, want a profile update without a mobile", evs[0])
	}
}

func TestChangeMobile_InvalidChangesNothing(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.ChangeMobile("12345", testNow); !errors.Is(err, membership.ErrMobileInvalid) {
		t.Fatalf("ChangeMobile = %v, want ErrMobileInvalid", err)
	}
	if m.Mobile() != "" || m.HasPendingEvents() {
		t.Fatal("an invalid mobile changed the member")
	}
}

// A profile edit and a mobile in one command are one profile update.
func TestChangeMobile_FoldsIntoThePendingProfileUpdate(t *testing.T) {
	t.Parallel()
	m := storedMember(t)
	if err := m.UpdateProfile("Area Manager", "", "", testNow); err != nil {
		t.Fatal(err)
	}
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	evs := m.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want one profile update", len(evs))
	}
	ev := evs[0].(membership.ProfileUpdatedEvent)
	if ev.Designation != "Area Manager" || ev.Mobile != "+919829012345" {
		t.Fatalf("event = %#v", ev)
	}
}

// A profile edit of a member with a mobile carries it: every profile update states the whole profile.
func TestUpdateProfile_CarriesTheMobile(t *testing.T) {
	t.Parallel()
	s := membership.Snapshot{ID: newMembershipID(t), PersonID: newPersonID(t), TenantID: newTenantID(t),
		Status: membership.StatusActive, JoinedAt: testNow, Mobile: "+919829012345"}
	m := membership.UnmarshalFromDB(s)
	if err := m.UpdateProfile("Rep", "", "", testNow); err != nil {
		t.Fatal(err)
	}
	if ev := m.PullEvents()[0].(membership.ProfileUpdatedEvent); ev.Mobile != "+919829012345" {
		t.Fatalf("event mobile = %q", ev.Mobile)
	}
}

// A new member's mobile rides their registration (the one event the batch insert drains), never a
// second event.
func TestChangeMobile_OnANewMemberRidesTheRegistration(t *testing.T) {
	t.Parallel()
	m, err := membership.New(newMembershipID(t), newPersonID(t), newTenantID(t), "", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ChangeMobile("9829012345", testNow); err != nil {
		t.Fatal(err)
	}
	if !m.OnlyRegisteredPending() {
		t.Fatal("the mobile of a new member recorded more than its registration")
	}
	if r := m.PullEvents()[0].(membership.Registered); r.Mobile != "+919829012345" {
		t.Fatalf("registered mobile = %q", r.Mobile)
	}
}

func TestNewImported_CarriesTheRowsMobile(t *testing.T) {
	t.Parallel()
	in := membership.ImportedMember{ID: newMembershipID(t), PersonID: newPersonID(t), TenantID: newTenantID(t),
		ImportID: ids.NewV7().String(), Mobile: "98290 12345"}
	m, err := membership.NewImported(in, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if m.Mobile() != "+919829012345" {
		t.Fatalf("Mobile() = %q", m.Mobile())
	}
	if r := m.PullEvents()[0].(membership.Registered); r.Mobile != "+919829012345" {
		t.Fatalf("registered mobile = %q", r.Mobile)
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
