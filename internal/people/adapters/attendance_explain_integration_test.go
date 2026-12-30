//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

//nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

// Both directions of the day list read one member's range from the one-day-per-date index.
func TestAttendanceDayList_UsesTheMemberDateIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	// 100 members with 200 days each
	tid, member := uuid.NewString(), uuid.NewString()
	_, err = owner.Exec(ctx, `INSERT INTO people.attendance_days
		(id, tenant_id, membership_id, business_date, started_at, late_minutes, worked_minutes, start_note, end_note)
		SELECT gen_random_uuid(), $1::uuid, CASE WHEN m = 0 THEN $2::uuid ELSE md5(m::text)::uuid END,
		       DATE '2026-01-01' + d, now(), 0, 0, '', ''
		FROM generate_series(0, 99) m, generate_series(0, 199) d`, tid, member)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE people.attendance_days`)
	require.NoError(t, err)

	var id pgtype.UUID
	require.NoError(t, id.Scan(member))
	date := func(y int) pgtype.Date {
		return pgtype.Date{Time: time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true}
	}
	for _, name := range []string{"ListAttendanceDaysNewestFirst", "ListAttendanceDaysOldestFirst"} {
		st := pgtest.ShippedStatement(t, "sql/attendance.sql", name)
		args := st.Args(t, nil, map[string]any{"tenant_id": tid, "membership_id": id, "from_date": date(2000), "to_date": date(9999), "page_size": 51})
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tid))
		plan, err := st.Plan(ctx, tx, args...)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, plan, "uq_attendance_days_member_date", "%s:\n%s", name, plan)
	}
}

// The company-wide correction pages and one member's sign-ins each walk their own index.
func TestCorrectionAndSignInLists_UseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	tid, member := uuid.NewString(), uuid.NewString()
	_, err = owner.Exec(ctx, `INSERT INTO people.attendance_corrections
		(id, tenant_id, membership_id, business_date, start_at, reason, state, requested_by, requested_at)
		SELECT gen_random_uuid(), $1::uuid, md5((g % 100)::text)::uuid, DATE '2020-01-01' + g / 100, now(), 'r', 'approved',
		       md5('r')::uuid, TIMESTAMPTZ '2020-01-01' + g * INTERVAL '1 minute'
		FROM generate_series(1, 20000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO people.sign_ins (session_id, tenant_id, membership_id, signed_in_at)
		SELECT gen_random_uuid(), $1::uuid, CASE WHEN g % 100 = 0 THEN $2::uuid ELSE md5((g % 100)::text)::uuid END,
		       TIMESTAMPTZ '2020-01-01' + g * INTERVAL '1 minute'
		FROM generate_series(1, 20000) g`, tid, member)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE people.attendance_corrections, people.sign_ins`)
	require.NoError(t, err)

	var id pgtype.UUID
	require.NoError(t, id.Scan(member))
	at := func(y int) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true}
	}
	corrections := map[string]any{"tenant_id": tid, "page_size": 51}
	for _, c := range []struct {
		file, name, index string
		args              map[string]any
	}{
		{"sql/attendance_corrections.sql", "ListAttendanceCorrectionsByRequested", "idx_attendance_corrections_requested", corrections},
		{"sql/attendance_corrections.sql", "ListAttendanceCorrectionsByDate", "idx_attendance_corrections_date", corrections},
		{"sql/sign_ins.sql", "ListSignIns", "idx_sign_ins_member", map[string]any{
			"tenant_id": tid, "membership_id": id, "from_at": at(2000), "until_at": at(2100), "page_size": 51,
		}},
	} {
		st := pgtest.ShippedStatement(t, c.file, c.name)
		args := st.Args(t, nil, c.args)
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tid))
		plan, err := st.Plan(ctx, tx, args...)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, plan, c.index, "%s:\n%s", c.name, plan)
	}
}

// Both orders of the company-wide leave list, and the register's overlap read, walk an index.
func TestLeaveRequestReads_UseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	tid, account, kind := uuid.NewString(), uuid.NewString(), uuid.NewString()
	_, err = owner.Exec(ctx, `INSERT INTO people.leave_types (id, tenant_id, code, name, paid, unlimited, yearly_quota_half_days, carry_forward_max_half_days, half_day_allowed, active)
		VALUES ($2::uuid, $1::uuid, 'CL', 'Casual', true, false, 24, 0, false, true)`, tid, kind)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO people.leave_accounts (id, tenant_id, membership_id, leave_year) VALUES ($2::uuid, $1::uuid, md5('m')::uuid, 2027)`, tid, account)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO people.leave_requests
		(id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at, decision_reason, cancel_reason)
		SELECT gen_random_uuid(), $1::uuid, $2::uuid, md5('m')::uuid, $3::uuid, DATE '2000-01-01' + g, DATE '2000-01-01' + g, 'full', 'full', 2, '', 'approved',
		       TIMESTAMPTZ '2000-01-01' + g * INTERVAL '1 day', '', ''
		FROM generate_series(1, 20000) g`, tid, account, kind)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE people.leave_requests`)
	require.NoError(t, err)

	date := func(y, d int) pgtype.Date {
		return pgtype.Date{Time: time.Date(y, 1, d, 0, 0, 0, 0, time.UTC), Valid: true}
	}
	for _, c := range []struct {
		name, index string
		args        map[string]any
	}{
		{"ListLeaveRequestsByFromDesc", "idx_leave_requests_from", map[string]any{"tenant_id": tid, "page_size": 51}},
		{"ListLeaveRequestsByAppliedDesc", "idx_leave_requests_applied", map[string]any{"tenant_id": tid, "page_size": 51}},
		{"ListLeaveRequestsOverlapping", "idx_leave_requests_", map[string]any{
			"tenant_id": tid, "from_date": date(2020, 1), "to_date": date(2020, 31), "states": []string{"approved"},
		}},
	} {
		st := pgtest.ShippedStatement(t, "sql/leave.sql", c.name)
		args := st.Args(t, nil, c.args)
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tid))
		plan, err := st.Plan(ctx, tx, args...)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, plan, c.index, "%s:\n%s", c.name, plan)
	}
}
