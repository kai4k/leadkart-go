//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Review RG1-C2 over the real routes: every Home widget fed by Dispatch reads inside the
// caller's lead scope, the scope the dispatch list applies (C-3, ADR 0076 N-9). A rep who
// tracks their own parcels sees their own notes on the Home, never another rep's.
package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestHTTP_HomeSummary_DispatchWidgetsFollowTheCallersLeadScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "homescope")
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.GrantOverrides(t, owner.AccessToken, rep.MembershipID, []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read}, nil)
	repTok := f.LoginToken(t, rep.Email, rep.Password)

	mineOrder := f.OrderOnLead(t, owner, f.SeedLeadAssignedTo(t, owner.TenantID, rep.MembershipID))
	otherOrder := f.OrderOnLead(t, owner, f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString()))
	mineNote := f.PendingNote(t, owner.AccessToken, mineOrder)
	f.PendingNote(t, owner.AccessToken, otherOrder)

	summary := func(tok string) ports.SummaryDto {
		t.Helper()
		st, body := f.HomeSummary(t, tok, "office")
		require.Equal(t, http.StatusOK, st, string(body))
		var s ports.SummaryDto
		require.NoError(t, json.Unmarshal(body, &s))
		return s
	}
	dispatchStation := func(s ports.SummaryDto) int64 {
		t.Helper()
		require.NotNil(t, s.Widgets.Campus)
		for _, st := range s.Widgets.Campus.Stations {
			if st.Key == "dispatch" {
				return st.Count
			}
		}
		t.Fatalf("no dispatch station: %+v", s.Widgets.Campus.Stations)
		return 0
	}

	mine := summary(repTok)
	require.EqualValues(t, 1, dispatchStation(mine), "the rep's station counts only the notes of their own orders")
	require.NotNil(t, mine.Widgets.Campus.Peeks.Dispatch)
	require.EqualValues(t, 1, mine.Widgets.Campus.Peeks.Dispatch.ToSend)
	require.Len(t, mine.Widgets.Campus.Peeks.Dispatch.Rows, 1)
	require.Equal(t, mineNote, mine.Widgets.Campus.Peeks.Dispatch.Rows[0].ID, "never another rep's note")
	require.NotNil(t, mine.Widgets.Today)
	for _, row := range mine.Widgets.Today.Items {
		if row.Kind == "parcels_need_note" {
			require.Equal(t, mineNote, row.ID)
			require.EqualValues(t, 1, *row.Subject.Items)
		}
	}

	require.EqualValues(t, 2, dispatchStation(summary(owner.AccessToken)), "the owner sees the whole company")
}
