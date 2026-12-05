//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — the table CHECK is a database rule: the test inserts rows that violate it as
// the schema owner, which the aggregates never build.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0077: a move made by platform staff is stored with the operator's person and no member, in the
// lead's assignment history and in the reminder history, and reads back as such; a member's rows are
// unchanged.
func TestStaffStamp_LeadAndReminderHistoryRoundTrip(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	leadHistory := adapters.NewAssignmentHistoryRepository(pool, tx)
	reminderHistory := adapters.NewReminderAssignmentHistoryPG(pool, tx)

	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	leaver, heir, operator := uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
	require.NoError(t, err)
	require.NoError(t, leads.Add(tctx, l))
	require.NoError(t, leads.UpdateByID(tctx, tid, l.ID(), func(x *crmlead.CrmLead) (bool, error) { return true, x.Assign(leaver, leaver, "", now) }))
	r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), leaver, leaver, now.Add(time.Hour), "call", now)
	require.NoError(t, err)
	require.NoError(t, reminders.Add(tctx, r))

	require.NoError(t, leads.UpdateByID(tctx, tid, l.ID(), func(x *crmlead.CrmLead) (bool, error) {
		return true, x.AssignInBatchAs(heir, "", operator, "Left the company", uuid.NewString(), now.Add(time.Minute))
	}))
	entry, err := assignmenthistory.NewAs(assignmenthistory.ID(ids.NewV7().String()), tid, l.ID(), leaver, heir, "", operator, "Left the company", now.Add(time.Minute), now.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, leadHistory.Add(tctx, entry))
	require.NoError(t, reminders.UpdateByID(tctx, tid, r.ID(), func(x *reminder.Reminder) (bool, error) {
		return true, x.ReassignAs(heir, "", operator, "Left the company", "", now.Add(time.Minute))
	}))

	rows, err := leadHistory.ListPageByLead(tctx, tid, l.ID(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows.Items, 1)
	require.True(t, rows.Items[0].ByStaff())
	require.Equal(t, operator, rows.Items[0].ActOperatorID())
	require.Empty(t, rows.Items[0].AssignedByMembershipID())

	moves, err := reminderHistory.ListByLead(tctx, tid, l.ID(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, moves.Items, 1)
	require.True(t, moves.Items[0].BySupport)
	require.Empty(t, moves.Items[0].AssignedBy)
}

// The three history tables hold exactly one actor per row: a member, or platform staff, never both and
// never neither.
func TestStaffStamp_TheHistoryTablesRequireExactlyOneActor(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	member, operator := uuid.New(), uuid.New()
	lead := uuid.New()
	tenantID := uuid.New()
	// the two valid rows go back with the test (this test seeds no lead, so it does not use crmSeedOwner)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.assignment_history", Where: "tenant_id = $1", Args: []any{tenantID}})
	for name, tc := range map[string]struct {
		by, op *uuid.UUID
		ok     bool
	}{
		"a member":       {&member, nil, true},
		"platform staff": {nil, &operator, true},
		"both":           {&member, &operator, false},
		"neither":        {nil, nil, false},
	} {
		_, err := owner.Exec(ctx, `INSERT INTO crm.assignment_history (id, tenant_id, lead_id, assignee_membership_id, assigned_by_membership_id, act_operator_id, assigned_at)
			VALUES ($1, $2, $3, $4, $5, $6, now())`, uuid.New(), tenantID, lead, member, tc.by, tc.op)
		if tc.ok {
			require.NoError(t, err, name)
			continue
		}
		require.Error(t, err, "%s must violate the one-actor CHECK", name)
	}
}
