//go:build integration

// arch-test:no-timeout-needed — newPRE2E → newE2EFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Review RG1-I2 over the real routes: the Home's approvals (and the permission-requests row of
// today) are the caller's approver queue exactly. A Team Lead decides only for their reports,
// so their badge counts their reports' requests, never another team's; the owner's counts all.
package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_HomeSummary_ApprovalsAreTheCallersApproverQueue(t *testing.T) {
	w := newPRE2E(t)
	f := w.f
	p := permission.IdentityPermissions
	_, mineTok := w.exec(t) // reports to the Team Lead
	theirs := f.createMember(t, w.owner, "peerrep")
	f.assignRole(t, w.owner.AccessToken, theirs.membershipID, f.roleIDByName(t, w.owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+theirs.membershipID+"/manager", w.owner.AccessToken,
		identityports.AssignUserManagerRequest{ManagerID: w.peer.membershipID}); r.status != http.StatusOK {
		t.Fatalf("set manager: %d %s", r.status, r.body)
	}
	theirsTok := f.loginToken(t, theirs.email, theirs.password)
	for _, tok := range []string{mineTok, theirsTok} {
		if sub, _ := f.requestElevation(t, tok, p.Tasks.WorkItems.Reassign); sub.status != http.StatusCreated {
			t.Fatalf("submit: %d %s", sub.status, sub.body)
		}
	}

	home := func(tok string) ports.SummaryDto {
		t.Helper()
		st, body := f.homeSummary(t, tok, "owner")
		require.Equal(t, http.StatusOK, st, string(body))
		var s ports.SummaryDto
		require.NoError(t, json.Unmarshal(body, &s))
		return s
	}
	queueIDs := func(tok string) []string {
		var ids []string
		for _, r := range f.approverQueue(t, tok).Requests {
			ids = append(ids, r.ID)
		}
		slices.Sort(ids)
		return ids
	}
	for name, tok := range map[string]string{"Team Lead": w.tlTok, "peer Team Lead": w.peerTk, "owner": w.owner.AccessToken} {
		s := home(tok)
		want := queueIDs(tok)
		require.NotNil(t, s.Widgets.Approvals, name)
		require.EqualValues(t, len(want), s.Widgets.Approvals.Count, "%s: the badge counts exactly the queue the click opens", name)
		var got []string
		for _, it := range s.Widgets.Approvals.Items {
			got = append(got, it.ID)
		}
		slices.Sort(got)
		require.Equal(t, want, got, "%s: the same requests", name)
	}
	require.EqualValues(t, 1, home(w.tlTok).Widgets.Approvals.Count, "a Team Lead decides only for their own report")
	require.EqualValues(t, 2, home(w.owner.AccessToken).Widgets.Approvals.Count, "the owner decides for the whole company")

	// A member the queue lets decide nothing has no approvals widget.
	_, execTok := w.exec(t)
	require.Nil(t, home(execTok).Widgets.Approvals)
}
