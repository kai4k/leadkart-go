package command_test

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// historyOf lists every stored row of one member, newest first.
func historyOf(t *testing.T, w *authzWorld, id memberid.ID) []membership.ReportingChange {
	t.Helper()
	rows, err := w.history.ListForMember(t.Context(), awTenant, id, awClock().Add(24*3600e9), "~", 100)
	if err != nil {
		t.Fatalf("list history: %v", err)
	}
	return rows
}

// ADR 0076 L12: every manager change appends one row (who, from, to, by whom, why, when) in the
// same transaction as the change.
func TestReportingHistory_ManagerSetReplaceAndClearAreRecorded(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	m1 := w.memberReporting(t, ownerM.ID(), w.manager)
	m2 := w.memberReporting(t, ownerM.ID(), w.manager)
	exec := w.member(t, w.exec)
	admin := w.adminActor(t)
	h := w.handlers()

	set := func(mgr memberid.ID, reason string) {
		t.Helper()
		if err := h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), ManagerID: mgr, Reason: reason, Actor: admin}); err != nil {
			t.Fatalf("set manager: %v", err)
		}
	}
	set(m1.ID(), "joined the north team")
	set(m2.ID(), "")
	if err := h.clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: admin}); err != nil {
		t.Fatalf("clear manager: %v", err)
	}

	rows := historyOf(t, w, exec.ID())
	if len(rows) != 3 {
		t.Fatalf("history has %d rows, want 3 (set, replace, clear): %+v", len(rows), rows)
	}
	// newest first: clear, replace, set
	if rows[0].PreviousManagerID != m2.ID() || !rows[0].ManagerID.IsZero() {
		t.Errorf("clear row = %s -> %s, want %s -> none", rows[0].PreviousManagerID, rows[0].ManagerID, m2.ID())
	}
	if rows[1].PreviousManagerID != m1.ID() || rows[1].ManagerID != m2.ID() {
		t.Errorf("replace row = %s -> %s, want %s -> %s", rows[1].PreviousManagerID, rows[1].ManagerID, m1.ID(), m2.ID())
	}
	first := rows[2]
	if !first.PreviousManagerID.IsZero() || first.ManagerID != m1.ID() {
		t.Errorf("first row = %s -> %s, want none -> %s", first.PreviousManagerID, first.ManagerID, m1.ID())
	}
	if first.ChangedBy != admin.MembershipID() || first.Reason != "joined the north team" || !first.ChangedAt.Equal(awClock()) || first.TenantID != awTenant || first.MembershipID != exec.ID() {
		t.Errorf("first row = %+v, want changed by %s, the reason, at %s", first, admin.MembershipID(), awClock())
	}
}

// The reason is stored in a 500-character column: a longer one, or one holding NUL, is refused
// with its field-named code before anything runs (never a 500 from the CHECK).
func TestReportingHistory_ReasonIsBoundedBeforeAnythingRuns(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	mgr := w.memberReporting(t, ownerM.ID(), w.manager)
	exec := w.member(t, w.exec)
	h := w.handlers()
	for _, reason := range []string{strings.Repeat("x", command.MaxReasonChars+1), "bad\x00reason"} {
		err := h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), ManagerID: mgr.ID(), Reason: reason, Actor: w.adminActor(t)})
		if _, ok := textlimit.Of(err); !ok {
			t.Errorf("reason %.12q...: err = %v, want a *textlimit.Error", reason, err)
		}
	}
	if err := h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), ManagerID: mgr.ID(), Reason: strings.Repeat("é", command.MaxReasonChars), Actor: w.adminActor(t)}); err != nil {
		t.Errorf("a reason of exactly %d characters: %v", command.MaxReasonChars, err)
	}
}

// The same bound guards the other three writers of the column, each under its own field name.
func TestReportingHistory_ClearTransferAndCreateBoundTheReason(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", command.MaxReasonChars+1)
	w := newTransferWorld(t, false)
	admin := w.adminActor(t)
	createH, _ := w.createUserHandler(t)
	create := createUserCmd(t, faketest.New(t).Email("long"), admin)
	create.ManagerID, create.ManagerReason = w.tl2.ID(), long
	_, createErr := createH.Handle(t.Context(), create)
	_, transferErr := w.h.Handle(t.Context(), command.TransferReportsCommand{TenantID: awTenant, FromMembershipID: w.leaver.ID(), NewManagerID: w.tl2.ID(), Reason: long, Actor: admin})
	clearErr := w.handlers().clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: w.exec1.ID(), Reason: long, Actor: admin})
	for field, err := range map[string]error{"manager_reason": createErr, "transfer reason": transferErr, "clear reason": clearErr} {
		if _, ok := textlimit.Of(err); !ok {
			t.Errorf("%s: err = %v, want a *textlimit.Error", field, err)
		}
	}
	if got := w.history.All(); len(got) != 0 {
		t.Errorf("history = %+v after refusals, want none", got)
	}
}

// A change that leaves the link as it was is not a change: no row.
func TestReportingHistory_NoChangeWritesNoRow(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	mgr := w.memberReporting(t, ownerM.ID(), w.manager)
	exec := w.memberReporting(t, mgr.ID(), w.exec)
	h := w.handlers()
	if err := h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), ManagerID: mgr.ID(), Actor: w.adminActor(t)}); err != nil {
		t.Fatalf("set the same manager: %v", err)
	}
	loner := w.member(t, w.exec)
	if err := h.clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: loner.ID(), Actor: w.adminActor(t)}); err != nil {
		t.Fatalf("clear a missing manager: %v", err)
	}
	if got := w.history.All(); len(got) != 0 {
		t.Fatalf("history = %+v, want no rows", got)
	}
}

// A refused change leaves no row behind.
func TestReportingHistory_RefusedChangeWritesNoRow(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	exec := w.member(t, w.exec)
	peer := actorAs(t, w.member(t, w.exec).ID(), authority.RankUser, tenantAdminEffective()...)
	err := w.handlers().setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), ManagerID: ownerM.ID(), Actor: peer})
	if err == nil {
		t.Fatal("a peer set the manager, want a refusal")
	}
	if got := w.history.All(); len(got) != 0 {
		t.Fatalf("history = %+v after a refusal, want no rows", got)
	}
}

// Platform staff (an operator in a foreign company, an impersonation session) are not members of
// the company: the row carries no member and the operator's person for the platform's own trail.
func TestReportingHistory_PlatformStaffChangesCarryTheOperatorNotAMember(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	mgr := w.memberReporting(t, ownerM.ID(), w.manager)
	exec := w.member(t, w.exec)
	op := person.ID(awID(8123))
	r := authority.RankOwner.Int()
	staff, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9999)), TenantID: "44444444-4444-4444-4444-444444444444",
		Rank: &r, IsSuperUser: true, MayManageRoles: true, OperatorPersonID: op})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	if err := w.handlers().setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID(), ManagerID: mgr.ID(), Reason: "support fix", Actor: staff}); err != nil {
		t.Fatalf("set manager as staff: %v", err)
	}
	rows := historyOf(t, w, exec.ID())
	if len(rows) != 1 {
		t.Fatalf("history has %d rows, want 1", len(rows))
	}
	if !rows[0].ChangedBy.IsZero() || rows[0].OperatorPersonID != op || !rows[0].ByPlatformStaff() {
		t.Errorf("row = %+v, want no member, operator %s", rows[0], op)
	}
}

// ADR 0076 L12 + L8: the bulk transfer writes one row per MOVED report, all sharing one batch id,
// each carrying the call's reason. A skipped report writes nothing.
func TestReportingHistory_TransferWritesOneBatchRowPerMovedReport(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	admin := w.adminActor(t)
	if _, err := w.transfer(t, admin, w.tl2.ID()); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	all := w.history.All()
	if len(all) != 2 {
		t.Fatalf("history has %d rows, want one per moved report: %+v", len(all), all)
	}
	batch := all[0].BatchID
	if batch == "" {
		t.Fatal("transfer rows carry no batch id")
	}
	seen := map[memberid.ID]bool{}
	for _, r := range all {
		seen[r.MembershipID] = true
		if r.BatchID != batch || r.Reason != "left the company" || r.PreviousManagerID != w.leaver.ID() || r.ManagerID != w.tl2.ID() || r.ChangedBy != admin.MembershipID() {
			t.Errorf("row %+v: want batch %s, the reason, %s -> %s, by %s", r, batch, w.leaver.ID(), w.tl2.ID(), admin.MembershipID())
		}
	}
	if !seen[w.exec1.ID()] || !seen[w.exec2.ID()] {
		t.Errorf("rows cover %v, want both reports", seen)
	}
}

func TestReportingHistory_TransferSkippedReportsWriteNoRow(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, true) // the manager is still here: an equal-rank peer moves nothing
	peer := actorAs(t, w.tl2.ID(), authority.RankTeamLead, "identity.users.update")
	if _, err := w.transfer(t, peer, w.tl2.ID()); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if got := w.history.All(); len(got) != 0 {
		t.Fatalf("history = %+v, want none: every report was skipped", got)
	}
}
