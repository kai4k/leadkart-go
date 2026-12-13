package command_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Lane OW: the profile write carries the member's mobile. Absent leaves it as it is; the member sets
// their own; another member's is set only at the Administrator tier, so a manager may still edit a
// report's designation (and resend the mobile it already holds) but not change the number.
func TestUpdateUserProfile_Mobile(t *testing.T) {
	t.Parallel()
	const mobile, other = "+919829012345", "+919829054321"
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name    string
		by      string // self, admin or manager
		start   string
		mobile  *string
		want    string
		wantErr error
	}{
		{name: "the member sets their own", by: "self", mobile: ptr("98290 12345"), want: mobile},
		{name: "an admin sets a report's", by: "admin", mobile: ptr(mobile), want: mobile},
		{name: "an admin clears it", by: "admin", start: mobile, mobile: ptr(""), want: ""},
		{name: "a manager may not set a report's", by: "manager", mobile: ptr(mobile), wantErr: authority.ErrAdminTierOnly},
		{name: "a manager may resend the one it holds", by: "manager", start: mobile, mobile: ptr(mobile), want: mobile},
		{name: "absent leaves it as it is", by: "manager", start: mobile, want: mobile},
		{name: "an invalid number is refused", by: "admin", mobile: ptr("12345"), wantErr: membership.ErrMobileInvalid},
		{name: "another current member's number is refused", by: "admin", mobile: ptr(other), wantErr: membership.ErrMobileTaken},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			adminM, mgr := w.member(t, w.admin), w.member(t, w.manager)
			w.memberSnap(t, membership.Snapshot{Mobile: other})
			target := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.exec}), ReportsTo: mgr.ID(), Mobile: c.start})
			actor := map[string]authority.Actor{
				"self":    actorAs(t, target.ID(), authority.RankUser),
				"admin":   actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...),
				"manager": actorAs(t, mgr.ID(), authority.RankManager, permission.IdentityPermissions.Users.Update),
			}[c.by]
			h := command.NewUpdateUserProfileHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, awClock)
			err := h.Handle(t.Context(), command.UpdateUserProfileCommand{TenantID: awTenant, MembershipID: target.ID(), Designation: "Rep", Mobile: c.mobile, Actor: actor})
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("err = %v, want %v", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			got, err := w.members.GetByID(t.Context(), awTenant, target.ID())
			if err != nil || got.Mobile() != c.want || got.Designation() != "Rep" {
				t.Fatalf("member = %q %q, %v; want mobile %q", got.Mobile(), got.Designation(), err, c.want)
			}
		})
	}
}

// Lane OW: adding a member may give their mobile; it is stored in E.164 and a bad one adds nobody.
func TestCreateUser_Mobile(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	cmd := func(mobile string) command.CreateUserCommand {
		return command.CreateUserCommand{Actor: superActor(t), TenantID: tenant.ID("11111111-1111-1111-1111-111111111111"), Email: addr,
			Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "Recruit", LastName: "Test", Mobile: mobile}
	}
	members := newFakeMembershipRepo()
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), members, defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
	if _, err := h.Handle(t.Context(), cmd("12345")); !errors.Is(err, membership.ErrMobileInvalid) {
		t.Fatalf("a bad mobile: %v, want ErrMobileInvalid", err)
	}
	res, err := h.Handle(t.Context(), cmd("0 98290-12345"))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	m, err := members.GetByID(t.Context(), tenant.ID("11111111-1111-1111-1111-111111111111"), res.MembershipID)
	if err != nil || m.Mobile() != "+919829012345" {
		t.Fatalf("member mobile = %q, %v", m.Mobile(), err)
	}
}

// Lane OW: a team import row may carry the member's mobile. A bad one, one given twice in the chunk
// or one a current member holds fails the row under `mobile`; a leaver's number is free again; a
// committed row stores it in E.164 and the Registered event carries it.
func TestImportMembers_Mobile(t *testing.T) {
	t.Parallel()
	const held, leaver = "+919829012345", "+919829054321"
	withMobile := func(r command.ImportMemberRow, m string) command.ImportMemberRow { r.Mobile = m; return r }
	w := newImportWorld(t)
	w.memberSnap(t, membership.Snapshot{Mobile: held})
	w.memberSnap(t, membership.Snapshot{Mobile: leaver, Status: membership.StatusLeft, LeftAt: testNow})
	rows := []command.ImportMemberRow{
		withMobile(importRow("bad@import.test", w.exec), "12345"),
		withMobile(importRow("held@import.test", w.exec), "98290 12345"),
		withMobile(importRow("one@import.test", w.exec), "+91 98290 11111"),
		withMobile(importRow("twice@import.test", w.exec), "9829011111"),
		withMobile(importRow("leaver@import.test", w.exec), "09829054321"),
		importRow("none@import.test", w.exec),
	}
	results, err := w.run(t, w.adminActor(t), true, rows...)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	want := map[int]map[string][]string{0: {"mobile": {"invalid"}}, 1: {"mobile": {"mobile_taken"}}, 3: {"mobile": {"duplicate_in_import"}}}
	if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
	results, err = w.run(t, w.adminActor(t), false, rows[2], rows[4], rows[5])
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 3)
	got := map[string]string{}
	for _, r := range results {
		got[r.ID] = w.registeredOf(t, r.ID).Mobile
		m, err := w.members.GetByID(t.Context(), awTenant, membership.ID(r.ID))
		if err != nil || m.Mobile() != got[r.ID] {
			t.Fatalf("member %s mobile %q, Registered %q, %v", r.ID, m.Mobile(), got[r.ID], err)
		}
	}
	if got[results[0].ID] != "+919829011111" || got[results[1].ID] != leaver || got[results[2].ID] != "" {
		t.Fatalf("mobiles = %v", got)
	}
}

// A number taken between the judgement and the write (the index refuses it) is the company changing
// under the commit, as for an address.
func TestImportMembers_MobileTakenMeanwhileIsConflict(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	w.memberships = mobileTakenMembers{w.members}
	_, err := w.run(t, w.adminActor(t), false, importRow("one@import.test", w.exec))
	if !errors.Is(err, bulkimport.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

type mobileTakenMembers struct{ membership.Repository }

func (mobileTakenMembers) AddMany(context.Context, tenant.ID, []*membership.Membership) error {
	return membership.ErrMobileTaken
}
