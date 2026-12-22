//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Review RG1-C2 over the real routes: every Home widget fed by Dispatch reads inside the
// caller's lead scope, the scope the dispatch list applies (C-3, ADR 0076 N-9). A rep who
// tracks their own parcels sees their own notes on the Home, never another rep's.
package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestE2E_HomeSummary_DispatchWidgetsFollowTheCallersLeadScope(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "homescope")
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.grantOverrides(t, owner.AccessToken, rep.membershipID, []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read}, nil)
	repTok := f.loginToken(t, rep.email, rep.password)

	mineOrder := f.orderOnLead(t, owner, f.seedLeadAssignedTo(t, owner.TenantID, rep.membershipID))
	otherOrder := f.orderOnLead(t, owner, f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString()))
	mineNote := f.pendingNote(t, owner.AccessToken, mineOrder)
	f.pendingNote(t, owner.AccessToken, otherOrder)

	summary := func(tok string) ports.SummaryDto {
		t.Helper()
		st, body := f.homeSummary(t, tok, "office")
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

// orderOnLead quotes and confirms an order for the lead and returns the order id.
func (f e2eFixture) orderOnLead(t *testing.T, owner registeredTenant, leadID string) string {
	t.Helper()
	_, orderID := f.quoteAndOrder(t, owner.AccessToken, leadID)
	return orderID
}

// pendingNote creates the consignment note of an order (pending: waiting to be sent).
func (f e2eFixture) pendingNote(t *testing.T, tok, orderID string) string {
	t.Helper()
	r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok,
		dispatchports.CreateConsignmentNoteRequest{OrderID: orderID, CarrierName: "Speedline Cargo", BoxCount: 1, WeightGrams: 1})
	var c dispatchports.CreateConsignmentNoteResponse
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	require.NoError(t, json.Unmarshal(r.body, &c))
	return c.ConsignmentNoteID
}
