//go:build integration

// arch-test:no-timeout-needed — newPRHTTP → newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Review RG1-I2 over the real routes: the Home's approvals (and the permission-requests row of
// today) are the caller's approver queue exactly. A Team Lead decides only for their reports,
// so their badge counts their reports' requests, never another team's; the owner's counts all.
package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_HomeSummary_ApprovalsAreTheCallersApproverQueue(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	p := permission.IdentityPermissions
	_, mineTok := w.Exec(t) // reports to the Team Lead
	theirs := f.CreateMember(t, w.Owner, "peerrep")
	f.AssignRole(t, w.Owner.AccessToken, theirs.MembershipID, f.RoleIDByName(t, w.Owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+theirs.MembershipID+"/manager", w.Owner.AccessToken,
		identityports.AssignUserManagerRequest{ManagerID: w.Peer.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("set manager: %d %s", r.Status, r.Body)
	}
	theirsTok := f.LoginToken(t, theirs.Email, theirs.Password)
	for _, tok := range []string{mineTok, theirsTok} {
		if sub, _ := f.RequestElevation(t, tok, p.Tasks.WorkItems.Reassign); sub.Status != http.StatusCreated {
			t.Fatalf("submit: %d %s", sub.Status, sub.Body)
		}
	}

	home := func(tok string) ports.SummaryDto {
		t.Helper()
		st, body := f.HomeSummary(t, tok, "owner")
		require.Equal(t, http.StatusOK, st, string(body))
		var s ports.SummaryDto
		require.NoError(t, json.Unmarshal(body, &s))
		return s
	}
	queueIDs := func(tok string) []string {
		var ids []string
		for _, r := range f.ApproverQueue(t, tok).Requests {
			ids = append(ids, r.ID)
		}
		slices.Sort(ids)
		return ids
	}
	for name, tok := range map[string]string{"Team Lead": w.TlTok, "peer Team Lead": w.PeerTk, "owner": w.Owner.AccessToken} {
		s := home(tok)
		want := queueIDs(tok)
		require.NotNil(t, s.Widgets.Approvals, name)
		require.EqualValues(t, len(want), s.Widgets.Approvals.Count, "%s: the badge counts exactly the queue the click opens", name)
		var got []string
		for _, it := range s.Widgets.Approvals.Items {
			got = append(got, it.ID)
		}
		slices.Sort(got)
		// the rows are the top of the counted queue (the Home lists HomeListRows of it, the rest is "View all")
		require.Len(t, got, min(len(want), query.HomeListRows), "%s: the top rows of the queue", name)
		for _, id := range got {
			require.Contains(t, want, id, "%s: a row is a request of the queue", name)
		}
	}
	require.EqualValues(t, 1, home(w.TlTok).Widgets.Approvals.Count, "a Team Lead decides only for their own report")
	require.EqualValues(t, 2, home(w.Owner.AccessToken).Widgets.Approvals.Count, "the owner decides for the whole company")

	// A member the queue lets decide nothing has no approvals widget.
	_, execTok := w.Exec(t)
	require.Nil(t, home(execTok).Widgets.Approvals)
}

// Review FA-I4 over the real routes: the badge counts only what the caller may decide. An
// Administrator outranks neither the owner nor another Administrator, so their requests are in
// neither the Administrator's queue nor their count; a member who has left can still be denied, so
// their request stays in both. The owner's count covers everyone but the owner.
func TestHTTP_HomeSummary_ApprovalsCountOnlyWhatTheCallerMayDecide(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	p := permission.IdentityPermissions
	peer := f.CreateMember(t, w.Owner, "peeradmin")
	f.AssignRole(t, w.Owner.AccessToken, peer.MembershipID, f.RoleIDByName(t, w.Owner.AccessToken, hosttest.RolesTenant.Administrator))
	leaver, leaverTok := w.Exec(t)
	for name, tok := range map[string]string{
		"owner": w.Owner.AccessToken, "peer administrator": f.LoginToken(t, peer.Email, peer.Password),
		"sales manager": w.MgrTok, "leaver": leaverTok,
	} {
		if sub, _ := f.RequestElevation(t, tok, p.Tasks.WorkItems.Reassign); sub.Status != http.StatusCreated {
			t.Fatalf("%s submits: %d %s", name, sub.Status, sub.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", w.Owner.AccessToken,
		identityports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}

	for name, c := range map[string]struct {
		tok  string
		want int
	}{
		// the leaver's request was cancelled by the deactivation (ADR 0077: cause requester_left)
		"Administrator": {w.AdTok, 1},             // the sales manager's
		"owner":         {w.Owner.AccessToken, 2}, // everyone's but the owner's own and the leaver's
	} {
		st, body := f.HomeSummary(t, c.tok, "owner")
		require.Equal(t, http.StatusOK, st, string(body))
		var s ports.SummaryDto
		require.NoError(t, json.Unmarshal(body, &s))
		require.NotNil(t, s.Widgets.Approvals, name)
		var queued, shown []string
		for _, r := range f.ApproverQueue(t, c.tok).Requests {
			queued = append(queued, r.ID)
		}
		for _, it := range s.Widgets.Approvals.Items {
			shown = append(shown, it.ID)
		}
		slices.Sort(queued)
		slices.Sort(shown)
		require.EqualValues(t, len(queued), s.Widgets.Approvals.Count, "%s: the badge counts the queue the click opens", name)
		require.Len(t, shown, min(len(queued), query.HomeListRows), "%s: the rows are the top of the counted requests", name)
		for _, id := range shown {
			require.Contains(t, queued, id, "%s: a row is a counted request", name)
		}
		require.EqualValues(t, c.want, s.Widgets.Approvals.Count, name)
	}
}
