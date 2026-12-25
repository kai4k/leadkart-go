//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends).
package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest/seeddb"
)

type reportNeighbours struct{}

func (reportNeighbours) OffsetMinutes(context.Context, tenancy.ID) (int, error) { return 330, nil }

func (reportNeighbours) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

// The CRM reports tie out with the leads and calls stored: every lead but a merged one is counted
// once, every call once, and a stage change records when the stage was reached.
func TestCRMReports_TieOutWithLeadsAndCalls(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	q := seeddb.New(owner)
	tid, rep := uuid.New(), uuid.New()
	at := time.Date(2026, 3, 2, 4, 30, 0, 0, time.UTC) // Monday 10:00 at +05:30
	stamp := func(at time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: at, Valid: true} }
	lead := func(phone string) uuid.UUID {
		id := uuid.New()
		require.NoError(t, q.SeedReportLead(ctx, seeddb.SeedReportLeadParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), Phone: &phone, Assignee: pgconv.PgUUID(rep), CreatedAt: stamp(at),
		}))
		return id
	}
	open, lost := lead("+919800000001"), lead("+919800000002")
	require.NoError(t, q.SeedReportLeadContacted(ctx, pgconv.PgUUID(open)))
	require.NoError(t, q.SeedReportLeadLost(ctx, seeddb.SeedReportLeadLostParams{
		ID: pgconv.PgUUID(lost), LostAt: stamp(at.Add(48 * time.Hour)), LostBy: pgconv.PgUUID(rep),
	}))
	for i, outcome := range []string{"connected", "no_answer", "busy"} {
		require.NoError(t, q.SeedReportCall(ctx, seeddb.SeedReportCallParams{
			TenantID: pgconv.PgUUID(tid), LeadID: pgconv.PgUUID(open), Outcome: outcome,
			LoggedBy: pgconv.PgUUID(rep), LoggedAt: stamp(at.Add(time.Duration(i) * time.Minute)),
		}))
	}

	pool := crmRepoFixture(t)
	reports := query.NewReports(adapters.NewReportReader(pool, pg.NewTransactor(pool)), reportNeighbours{}, reportNeighbours{})
	company := tenancy.ID(tid.String())
	ctx = withTenantCtx(ctx, tid)
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	period := reportperiod.Period{From: day, To: day.AddDate(0, 0, 6)}
	leads := query.ReportLeadFilter{TenantID: company}

	funnel, err := reports.Funnel(ctx, query.FunnelQuery{Period: period, Filter: leads})
	require.NoError(t, err)
	require.Equal(t, int64(2), funnel[0].Reached)
	require.Equal(t, int64(1), funnel[1].Reached, "the trigger stamped contacted_at")
	require.Equal(t, int64(1), funnel[0].LostHere)

	reasons, err := reports.LostReasons(ctx, query.LostReasonsQuery{Period: period, Filter: leads})
	require.NoError(t, err)
	require.Len(t, reasons, 1)
	require.Equal(t, int64(1), reasons[0].Leads)

	ageing, err := reports.LeadAgeing(ctx, query.LeadAgeingQuery{AsOf: period.To, Now: at, Filter: leads})
	require.NoError(t, err)
	require.Equal(t, int64(1), ageing[0].Open)

	calls := query.CallFilter{TenantID: company}
	hours, err := reports.CallsByHour(ctx, query.CallsByHourQuery{Period: period, Filter: calls})
	require.NoError(t, err)
	require.Equal(t, []query.CallHourRow{{Weekday: 1, Hour: 10, Calls: 3, Connected: 1, ConnectedBps: 3333}}, hours)

	// the list pages through the same three calls, newest first and oldest first
	for _, oldest := range []bool{false, true} {
		q := query.ListCallsQuery{TenantID: company, From: period.From, To: period.To, PageSize: 2, OldestFirst: oldest}
		first, err := reports.Calls(ctx, q)
		require.NoError(t, err)
		require.Len(t, first.Items, 2)
		require.True(t, first.HasMore)
		require.Equal(t, "Asha Medicals", first.Items[0].LeadName)
		require.Equal(t, oldest, first.Items[0].LoggedAt.Before(first.Items[1].LoggedAt))
	}

	// a caller who may not read the lead sees the calls, not the lead or the notes
	for _, c := range []struct {
		scope []string
		name  string
	}{{[]string{uuid.NewString()}, ""}, {[]string{rep.String()}, "Asha Medicals"}} {
		for _, oldest := range []bool{false, true} {
			page, err := reports.Calls(ctx, query.ListCallsQuery{TenantID: company, From: period.From, To: period.To, PageSize: 3, OldestFirst: oldest, LeadScope: c.scope})
			require.NoError(t, err)
			require.Len(t, page.Items, 3)
			require.Equal(t, c.name, page.Items[0].LeadName)
			require.Equal(t, c.name == "", page.Items[0].LeadID == "")
		}
	}

	// another member's scope reads none of them
	calls.Loggers = []string{uuid.NewString()}
	hours, err = reports.CallsByHour(ctx, query.CallsByHourQuery{Period: period, Filter: calls})
	require.NoError(t, err)
	require.Empty(t, hours)
}
