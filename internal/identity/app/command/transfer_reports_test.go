package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// transferWorld is a company with an owner, a sales manager, a leaver (a team lead who managed
// two executives) and a second team lead.
type transferWorld struct {
	*authzWorld
	ownerM, mgrM, leaver, tl2, exec1, exec2 *membership.Membership
	h                                       command.TransferReportsHandler
}

func newTransferWorld(t *testing.T, leaverActive bool) *transferWorld {
	t.Helper()
	w := &transferWorld{authzWorld: newAuthzWorld(t)}
	w.ownerM = w.member(t, w.owner)
	w.mgrM = w.memberReporting(t, w.ownerM.ID(), w.manager)
	leaver := membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.teamLead}), ReportsTo: w.mgrM.ID(), Status: membership.StatusLeft, LeftAt: testNow}
	if leaverActive {
		leaver.Status, leaver.LeftAt = membership.StatusActive, time.Time{}
	}
	w.leaver = w.memberSnap(t, leaver)
	w.tl2 = w.memberReporting(t, w.mgrM.ID(), w.teamLead)
	w.exec1 = w.memberReporting(t, w.leaver.ID(), w.exec)
	w.exec2 = w.memberReporting(t, w.leaver.ID(), w.exec)
	w.h = command.NewTransferReportsHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, w.history, awClock, func() string { return pinnedTransferBatch })
	return w
}

// M-7: the batch id the history rows share is minted by an injected factory, so it can be pinned.
const pinnedTransferBatch = "0190a000-0000-7000-8000-0000000000b1"

func TestTransferReports_HistoryRowsCarryTheInjectedBatchID(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	if _, err := w.transfer(t, w.adminActor(t), w.tl2.ID()); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	rows := w.history.All()
	if len(rows) == 0 {
		t.Fatal("no history rows")
	}
	for _, r := range rows {
		if r.BatchID != pinnedTransferBatch {
			t.Errorf("row batch %q, want %q", r.BatchID, pinnedTransferBatch)
		}
	}
}

func (w *transferWorld) transfer(t *testing.T, a authority.Actor, newManager memberid.ID) (command.TransferReportsResult, error) {
	t.Helper()
	return w.h.Handle(t.Context(), command.TransferReportsCommand{
		TenantID: awTenant, FromMembershipID: w.leaver.ID(), NewManagerID: newManager, Reason: "left the company", Actor: a,
	})
}

func (w *transferWorld) managerOf(t *testing.T, m *membership.Membership) memberid.ID {
	t.Helper()
	got, err := w.members.GetByID(t.Context(), awTenant, m.ID())
	if err != nil {
		t.Fatalf("load %s: %v", m.ID(), err)
	}
	return got.ReportsTo()
}

func (w *transferWorld) leave(t *testing.T, m *membership.Membership) {
	t.Helper()
	if err := w.members.UpdateByID(t.Context(), awTenant, m.ID(), func(x *membership.Membership) (bool, error) {
		return true, x.MarkLeft("left", membership.HandoverPlan{}, awClock())
	}); err != nil {
		t.Fatalf("deactivate %s: %v", m.ID(), err)
	}
}

func (w *transferWorld) switchOff(t *testing.T, m *membership.Membership) {
	t.Helper()
	if err := w.members.UpdateByID(t.Context(), awTenant, m.ID(), func(x *membership.Membership) (bool, error) {
		return true, x.SwitchOff("switched off", awClock())
	}); err != nil {
		t.Fatalf("switch off %s: %v", m.ID(), err)
	}
}

func skippedCodes(r command.TransferReportsResult) map[memberid.ID]string {
	out := map[memberid.ID]string{}
	for _, s := range r.Skipped {
		out[s.MembershipID] = s.Code
	}
	return out
}

// ADR 0076 L8: one call moves every direct report of a leaver to a new manager, deciding each
// report by the rules of a single manager change.
func TestTransferReports_MovesEveryReportToTheChosenManager(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	got, err := w.transfer(t, w.adminActor(t), w.tl2.ID())
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if len(got.Moved) != 2 || len(got.Skipped) != 0 {
		t.Fatalf("moved %v skipped %v, want both reports moved", got.Moved, got.Skipped)
	}
	for _, e := range []*membership.Membership{w.exec1, w.exec2} {
		if m := w.managerOf(t, e); m != w.tl2.ID() {
			t.Errorf("report %s now reports to %s, want %s", e.ID(), m, w.tl2.ID())
		}
	}
	if m := w.managerOf(t, w.leaver); m != w.mgrM.ID() {
		t.Errorf("the leaver's own link changed to %s: nothing but the reports is rewritten", m)
	}
}

// Without a manager_id the reports go to the leaver's effective manager (H5): the nearest active
// member above them, the Company Owner when nobody else is.
func TestTransferReports_DefaultsToTheLeaversEffectiveManager(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	if _, err := w.transfer(t, w.adminActor(t), ""); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	for _, e := range []*membership.Membership{w.exec1, w.exec2} {
		if m := w.managerOf(t, e); m != w.mgrM.ID() {
			t.Errorf("report %s now reports to %s, want the leaver's manager %s", e.ID(), m, w.mgrM.ID())
		}
	}
	w2 := newTransferWorld(t, false)
	w2.leave(t, w2.mgrM)
	// (only an owner may appoint the owner as a manager: nobody appoints a manager above themself)
	if _, err := w2.transfer(t, actorAs(t, w2.ownerM.ID(), authority.RankOwner, tenantAdminEffective()...), ""); err != nil {
		t.Fatalf("transfer with the manager gone: %v", err)
	}
	if m := w2.managerOf(t, w2.exec1); m != w2.ownerM.ID() {
		t.Errorf("with the manager gone the reports go to %s, want the owner %s", m, w2.ownerM.ID())
	}
}

// ADR 0069 D3 as amended: an actor who does not outrank the departed manager can still move that
// manager's reports, provided they have authority over each report.
func TestTransferReports_NoAuthorityOverALeaverIsNeeded(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	peer := actorAs(t, w.tl2.ID(), authority.RankTeamLead, permission.IdentityPermissions.Users.Update)
	got, err := w.transfer(t, peer, w.tl2.ID()) // the peer takes the reports themself
	if err != nil || len(got.Moved) != 2 {
		t.Fatalf("a peer team lead takes the leaver's reports: moved %v skipped %v err %v", got.Moved, got.Skipped, err)
	}
	// control: the same call while the equal-rank manager is still here
	w2 := newTransferWorld(t, true)
	peer2 := actorAs(t, w2.tl2.ID(), authority.RankTeamLead, permission.IdentityPermissions.Users.Update)
	got, err = w2.transfer(t, peer2, w2.tl2.ID())
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if len(got.Moved) != 0 || len(got.Skipped) != 2 {
		t.Fatalf("with an active equal-rank manager nothing may move: moved %v skipped %v", got.Moved, got.Skipped)
	}
	for id, code := range skippedCodes(got) {
		if code != command.SkipInsufficientRank {
			t.Errorf("report %s skipped as %q, want %q", id, code, command.SkipInsufficientRank)
		}
	}
}

func TestTransferReports_AReportThatCannotMoveIsSkippedTheOthersMove(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	// a team lead reporting to the leaver (a stale link): the new manager, also a team lead, does not outrank them
	stale := w.memberReporting(t, w.leaver.ID(), w.teamLead)
	got, err := w.transfer(t, w.adminActor(t), w.tl2.ID())
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	codes := skippedCodes(got)
	if len(codes) != 1 || codes[stale.ID()] != command.SkipManagerNotEligible {
		t.Errorf("skipped = %v, want only %s as %s", codes, stale.ID(), command.SkipManagerNotEligible)
	}
	if len(got.Moved) != 2 {
		t.Errorf("moved %v, want the two executives", got.Moved)
	}
	if m := w.managerOf(t, stale); m != w.leaver.ID() {
		t.Errorf("the skipped report's link changed to %s", m)
	}
}

func TestTransferReports_RefusesAWholeCallThatCannotSucceed(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	admin := w.adminActor(t)
	w.leave(t, w.tl2)
	for name, tc := range map[string]struct {
		to   memberid.ID
		want error
	}{
		"an unknown manager": {memberid.ID(awID(31337)), authority.ErrManagerNotEligible},
		"a manager who left": {w.tl2.ID(), authority.ErrManagerNotEligible},
		"the leaver":         {w.leaver.ID(), authority.ErrManagerNotEligible},
	} {
		if _, err := w.transfer(t, admin, tc.to); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if _, err := w.h.Handle(t.Context(), command.TransferReportsCommand{TenantID: awTenant, FromMembershipID: memberid.ID(awID(31338)), Actor: admin}); !errors.Is(err, command.ErrUserNotFound) {
		t.Errorf("unknown leaver: %v, want ErrUserNotFound", err)
	}
	locks := w.lock.calls
	if _, err := w.h.Handle(t.Context(), command.TransferReportsCommand{TenantID: awTenant, FromMembershipID: w.leaver.ID()}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("zero actor: %v, want ErrNoAuthority", err)
	}
	if w.lock.calls != locks {
		t.Error("the zero actor must be refused before the tenant lock")
	}
	for _, e := range []*membership.Membership{w.exec1, w.exec2} {
		if m := w.managerOf(t, e); m != w.leaver.ID() {
			t.Errorf("a refused call moved %s to %s", e.ID(), m)
		}
	}
}

// Each report is decided by the single-change rules: an actor with authority over neither
// executive moves nobody and each report says why.
func TestTransferReports_EveryReportIsDecidedByTheSingleChangeRules(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	junior := actorAs(t, w.exec1.ID(), authority.RankUser, permission.IdentityPermissions.Users.Update)
	got, err := w.transfer(t, junior, w.mgrM.ID())
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if len(got.Moved) != 0 || len(got.Skipped) != 2 {
		t.Errorf("a junior actor moved %v skipped %v, want nothing moved", got.Moved, got.Skipped)
	}
}

// ADR 0079 / BFF 5m: a switched-off (Inactive) member is still with the company, so the reports
// may move under them; only a member who left is refused.
func TestTransferReports_ASwitchedOffManagerMayTakeTheReports(t *testing.T) {
	t.Parallel()
	w := newTransferWorld(t, false)
	w.switchOff(t, w.tl2)
	got, err := w.transfer(t, w.adminActor(t), w.tl2.ID())
	if err != nil {
		t.Fatalf("transfer to a switched-off manager: %v", err)
	}
	if len(got.Moved) != 2 || len(got.Skipped) != 0 {
		t.Fatalf("moved %v skipped %v, want both reports moved", got.Moved, got.Skipped)
	}
	for _, e := range []*membership.Membership{w.exec1, w.exec2} {
		if m := w.managerOf(t, e); m != w.tl2.ID() {
			t.Errorf("report %s now reports to %s, want %s", e.ID(), m, w.tl2.ID())
		}
	}
}
