//go:build integration

//
// SQL-CONTRACT COVERAGE (ADR 0077): a handover round-trips with its nullable fields, results are
// written once per kind (a redelivery changes nothing), the latest handover of a member is the one
// read, and another company sees nothing.
// arch-test:no-timeout-needed — each test is a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0077): a handover round-trips with its nullable fields, results are
// written once per kind (a redelivery changes nothing), the latest handover of a member is the one
// read, and another company sees nothing.

package adapters_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

func TestMemberHandoverPG_RoundTripResultsOnceAndIsolation(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	store := adapters.NewMemberHandoverPG(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()
	ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.String()))
	ctxB := tenancy.WithID(t.Context(), tenancy.ID(tnB.String()))

	leaver, _ := seedHistoryMember(t, persons, members, tnA)
	lead, _ := seedHistoryMember(t, persons, members, tnA)
	admin, _ := seedHistoryMember(t, persons, members, tnA)

	latest, err := store.Latest(ctxA, tnA, leaver)
	require.NoError(t, err)
	require.Nil(t, latest, "a member who never had a handover has none")

	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	id := ids.NewV7().String()
	require.NoError(t, store.Insert(ctxA, command.HandoverRecord{
		ID: id, TenantID: tnA, MembershipID: leaver, RequestedBy: admin, Reason: "Left the company: resigned",
		WorkTo: membership.HandoverToAuto, WorkTarget: lead, ReportsTo: lead, ReportsMoved: 2, ReportsSkipped: 1, RequestsCancelled: 3,
		Lead: lead, MovedReports: []memberid.ID{lead, admin}, RequestsWaiting: 4, At: at,
		Plan: membership.HandoverPlan{ID: id, To: membership.HandoverToAuto, Target: lead, Manager: lead, Reason: "Left the company: resigned", RequestedBy: admin},
	}))

	got, err := store.Latest(ctxA, tnA, leaver)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, id, got.ID)
	require.Equal(t, membership.HandoverToAuto, got.WorkTo)
	require.Equal(t, lead, got.WorkTarget)
	require.Equal(t, 2, got.ReportsMoved)
	require.Equal(t, 1, got.ReportsSkipped)
	require.Equal(t, 3, got.RequestsCancelled)
	require.Equal(t, admin, got.RequestedBy)
	require.Equal(t, lead, got.Lead)
	require.Equal(t, []memberid.ID{lead, admin}, got.MovedReports)
	require.Equal(t, 4, got.RequestsWaiting)
	require.Equal(t, query.HandoverRunning, got.StatusAt(at.Add(time.Minute)), "no module has reported")
	require.Equal(t, query.HandoverNeedsAttention, got.StatusAt(at.Add(time.Hour)), "and none did within the bound (LVR-I4)")
	var kept integrationevents.MemberHandoverPlan
	require.NoError(t, json.Unmarshal(got.Plan, &kept))
	require.Equal(t, lead.String(), kept.ManagerMembershipID.String(), "the plan is kept for a retry")
	require.Equal(t, id, kept.HandoverID.String())
	retry, err := store.LatestForRetry(ctxA, tnA, leaver)
	require.NoError(t, err)
	require.Equal(t, []string{"leads", "tasks"}, retry.Missing)
	require.Equal(t, at, retry.Since.UTC())

	leads := command.HandoverResult{HandoverID: id, TenantID: tnA, Kind: command.HandoverKindLeads, Target: lead, Chosen: "auto", Assigned: 40, Remaining: 0, At: at}
	stored, err := store.InsertResult(ctxA, leads)
	require.NoError(t, err)
	require.True(t, stored)
	stored, err = store.InsertResult(ctxA, command.HandoverResult{HandoverID: id, TenantID: tnA, Kind: command.HandoverKindLeads, Chosen: "fallback", Assigned: 0, Remaining: 9, At: at})
	require.NoError(t, err, "a redelivery is dropped, not an error")
	require.False(t, stored, "and says it stored nothing")
	got, err = store.Latest(ctxA, tnA, leaver)
	require.NoError(t, err)
	require.Len(t, got.Results, 1)
	require.Equal(t, 40, got.Results[0].Assigned, "the first result stands")
	require.Equal(t, query.HandoverRunning, got.StatusAt(at), "tasks have not reported")

	_, err = store.InsertResult(ctxA, command.HandoverResult{HandoverID: id, TenantID: tnA, Kind: command.HandoverKindTasks, Chosen: "fallback", Remaining: 2, At: at})
	require.NoError(t, err)
	got, err = store.Latest(ctxA, tnA, leaver)
	require.NoError(t, err)
	require.Equal(t, query.HandoverNeedsOwner, got.StatusAt(at.Add(48*time.Hour)), "records stayed behind, whenever they reported")

	other, err := store.Latest(ctxB, tnB, leaver)
	require.NoError(t, err)
	require.Nil(t, other, "another company sees nothing")
}
