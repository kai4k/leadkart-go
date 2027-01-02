//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the permanent test database.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest/seeddb"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// A lead that already has its pending mature reminder takes no place in the scan's limit, so the
// leads behind it are reached. Once that reminder is settled the lead is read again, with the time it
// was last raised, so the worker can tell a new quiet spell from the one already raised.
func TestMatureLeadScanner_LeadsAlreadyRemindedDoNotFillTheWindow(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	pool := crmRepoFixture(t)
	assignee := ids.NewV7().String()
	// years before any other test's conversions: the scan reads every company under one limit
	converted := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	seed := func(at time.Time, phone string) crmlead.ID {
		id := ids.NewV7().String()
		require.NoError(t, f.tx.WithinTxPgxTenant(ctx, f.tid, func(ctx context.Context, tx pgx.Tx) error {
			return seeddb.New(tx).InsertSeedLead(ctx, seeddb.InsertSeedLeadParams{
				ID: id, TenantID: f.tid.String(), Stage: crmlead.StageConverted.String(), Temperature: crmlead.TemperatureWarm.String(),
				ContactName: "c", PhoneE164: &phone, CreatedAt: pgconv.PgRequiredTimestamp(at), Assignee: &assignee, ConvertedAt: pgconv.PgRequiredTimestamp(at),
			})
		}))
		return crmlead.ID(id)
	}
	reminded, waiting := seed(converted, "+919800000001"), seed(converted.Add(time.Hour), "+919800000002")
	r, err := reminder.NewMatureLeadReminder(reminder.ID(ids.NewV7().String()), f.tid, reminded, assignee, f.now.Add(time.Hour), "", f.now)
	require.NoError(t, err)
	require.NoError(t, f.reminders.Add(ctx, r))

	// this company's leads only: another test's older lead must not take the one place in the batch
	fromHere := jobs.MatureLeadCandidate{TenantID: f.tid, LeadID: crmlead.ID(uuid.Nil.String())}

	got, err := adapters.NewMatureLeadScannerPG(pool, f.tx).MatureLeads(t.Context(), converted.AddDate(1, 0, 0), fromHere, 1)

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, waiting, got[0].LeadID)

	// A reminder that was sent no longer holds the lead back.
	require.NoError(t, f.reminders.UpdateByID(ctx, f.tid, r.ID(), func(x *reminder.Reminder) (bool, error) {
		return true, x.MarkSent(assignee, f.now.Add(time.Minute))
	}))

	got, err = adapters.NewMatureLeadScannerPG(pool, f.tx).MatureLeads(t.Context(), converted.AddDate(1, 0, 0), fromHere, 1)

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, reminded, got[0].LeadID)
	require.True(t, f.now.Truncate(time.Microsecond).Equal(got[0].LastRaisedAt), "got %s", got[0].LastRaisedAt)
}

// A lead is mature after its own company's number of days, not the default 90.
func TestMatureLeadScanner_UsesEachCompanysDays(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	pool := crmRepoFixture(t)
	// older than any other test's conversions, so the shared limit reaches it
	converted := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	id := ids.NewV7().String()
	assignee, phone := ids.NewV7().String(), "+919800000003"
	require.NoError(t, f.tx.WithinTxPgxTenant(ctx, f.tid, func(ctx context.Context, tx pgx.Tx) error {
		return seeddb.New(tx).InsertSeedLead(ctx, seeddb.InsertSeedLeadParams{
			ID: id, TenantID: f.tid.String(), Stage: crmlead.StageConverted.String(), Temperature: crmlead.TemperatureWarm.String(),
			ContactName: "c", PhoneE164: &phone, CreatedAt: pgconv.PgRequiredTimestamp(converted), Assignee: &assignee, ConvertedAt: pgconv.PgRequiredTimestamp(converted),
		})
	}))
	s, err := leadsettings.New(f.tid)
	require.NoError(t, err)
	require.NoError(t, s.Replace(leadsettings.Input{MatureAfterDays: 400}, uuid.NewString, assignee, f.now))
	require.NoError(t, adapters.NewLeadSettingsRepository(pool, f.tx).Add(ctx, s))
	scanner := adapters.NewMatureLeadScannerPG(pool, f.tx)
	found := func(now time.Time) bool {
		got, err := scanner.MatureLeads(t.Context(), now, jobs.MatureLeadCandidate{}, 1000)
		require.NoError(t, err)
		return slices.ContainsFunc(got, func(c jobs.MatureLeadCandidate) bool { return c.LeadID == crmlead.ID(id) && c.MatureAfterDays == 400 })
	}

	require.False(t, found(converted.AddDate(0, 0, 399)))
	require.True(t, found(converted.AddDate(0, 0, 401)))
}
