package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// ADR 0076 4.1 step 1: POST /users takes an optional manager, decided by the same rules as
// PUT /users/{id}/manager, and the first reporting-line history row is written with the member.
func TestCreateUser_ManagerIsSetAndRecorded(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	mgr := w.memberReporting(t, ownerM.ID(), w.manager)
	h, _ := w.createUserHandler(t)
	admin := w.adminActor(t)

	cmd := createUserCmd(t, "joiner@authz-world.test", admin)
	cmd.ManagerID = mgr.ID()
	cmd.ManagerReason = "joins the north team"
	res, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("create with a manager: %v", err)
	}
	got, err := w.members.GetByID(t.Context(), awTenant, res.MembershipID)
	if err != nil {
		t.Fatalf("load the new member: %v", err)
	}
	if got.ReportsTo() != mgr.ID() {
		t.Fatalf("new member reports to %q, want %q", got.ReportsTo(), mgr.ID())
	}
	rows := historyOf(t, w, res.MembershipID)
	if len(rows) != 1 || !rows[0].PreviousManagerID.IsZero() || rows[0].ManagerID != mgr.ID() ||
		rows[0].ChangedBy != admin.MembershipID() || rows[0].Reason != "joins the north team" {
		t.Fatalf("history = %+v, want one row none -> %s by %s", rows, mgr.ID(), admin.MembershipID())
	}
}

func TestCreateUser_WithoutAManagerWritesNoHistory(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h, _ := w.createUserHandler(t)
	if _, err := h.Handle(t.Context(), createUserCmd(t, "solo@authz-world.test", w.adminActor(t))); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := w.history.All(); len(got) != 0 {
		t.Fatalf("history = %+v, want none", got)
	}
}

// The manager is judged exactly as PUT manager judges it, and a refusal creates nobody.
func TestCreateUser_ManagerRefusalsCreateNoOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		manager func(t *testing.T, w *authzWorld, owner *membership.Membership) membership.ID
		want    error
	}{
		{"an unknown manager", func(*testing.T, *authzWorld, *membership.Membership) membership.ID { return membership.ID(awID(7777)) }, authority.ErrManagerNotEligible},
		{"a manager who has left", func(t *testing.T, w *authzWorld, owner *membership.Membership) membership.ID {
			return w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.manager}), ReportsTo: owner.ID(), Status: membership.StatusLeft, LeftAt: testNow}).ID()
		}, authority.ErrManagerNotEligible},
		{"a manager more senior than the actor", func(_ *testing.T, _ *authzWorld, owner *membership.Membership) membership.ID { return owner.ID() }, authority.ErrInsufficientRank},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			ownerM := w.member(t, w.owner)
			h, persons := w.createUserHandler(t)
			cmd := createUserCmd(t, "nobody@authz-world.test", w.adminActor(t))
			cmd.ManagerID = tc.manager(t, w, ownerM)
			if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if _, err := persons.GetByEmail(t.Context(), cmd.Email); err == nil {
				t.Error("the person was created although the manager was refused")
			}
			if got := w.history.All(); len(got) != 0 {
				t.Errorf("history = %+v after a refusal", got)
			}
		})
	}
}

// The registration of a manually added member carries the manager they were placed under and whether
// that manager is Active: the facts the manager's notice is read from (design 4.8).
func TestCreateUser_RegisteredCarriesTheManagerAndWhetherActive(t *testing.T) {
	t.Parallel()
	registeredOf := func(t *testing.T, w *authzWorld, id membership.ID) membership.Registered {
		t.Helper()
		got, err := w.members.GetByID(t.Context(), awTenant, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got.PullEvents() {
			if r, ok := e.(membership.Registered); ok {
				return r
			}
		}
		t.Fatal("no Registered event recorded")
		return membership.Registered{}
	}
	t.Run("with an Active manager", func(t *testing.T) {
		t.Parallel()
		w := newAuthzWorld(t)
		mgr := w.memberReporting(t, w.member(t, w.owner).ID(), w.manager)
		h, _ := w.createUserHandler(t)
		cmd := createUserCmd(t, "joiner@authz-world.test", w.adminActor(t))
		cmd.ManagerID = mgr.ID()
		res, err := h.Handle(t.Context(), cmd)
		if err != nil {
			t.Fatal(err)
		}
		r := registeredOf(t, w, res.MembershipID)
		if r.Source != membership.SourceManual || r.ReportsTo != mgr.ID() || !r.ReportsToActive {
			t.Fatalf("got %+v, want manual, reports to %s, active", r, mgr.ID())
		}
	})
	t.Run("without a manager", func(t *testing.T) {
		t.Parallel()
		w := newAuthzWorld(t)
		h, _ := w.createUserHandler(t)
		res, err := h.Handle(t.Context(), createUserCmd(t, "solo@authz-world.test", w.adminActor(t)))
		if err != nil {
			t.Fatal(err)
		}
		r := registeredOf(t, w, res.MembershipID)
		if !r.ReportsTo.IsZero() || r.ReportsToActive {
			t.Fatalf("got %+v, want no manager", r)
		}
	})
}
