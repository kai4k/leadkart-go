//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds thirteen reminders as the schema owner, two arms of one member with two reminders in
// both; the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// "My reminders" is two reads (the ones assigned to the member, the ones held for them), merged on the (due, id) keyset
// and de-duplicated: paged through, every reminder appears once, in order, a page that ends the list says so, and no
// page is empty. The seed has five in each arm and three in both, the last three (read by both arms, counted once: six rows read, three reminders, the end of the list).
func TestFollowUps_MineIsPagedAcrossBothArms(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.reminders", Where: "tenant_id = md5($1::text)::uuid", Args: []any{"mp"}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, responsible_membership_id, type, state, due_at, created_at)
		SELECT md5('mp-r' || k)::uuid, md5('mp')::uuid, md5('mp-l' || k)::uuid,
		       CASE WHEN k <= 5 OR k >= 11 THEN md5('mp-member')::uuid ELSE md5('mp-leaver')::uuid END,
		       CASE WHEN k >= 6 THEN md5('mp-member')::uuid END,
		       'manual', 'pending', now() + (k * 2 || ' minutes')::interval, now()
		FROM generate_series(1, 13) k`)
	require.NoError(t, err)
	var tid tenant.ID
	var member string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('mp'), md5('mp-member')`).Scan(&tid, &member))
	tid = tenant.ID(uuid.MustParse(string(tid)).String())
	member = uuid.MustParse(member).String()
	repo := adapters.NewReminderRepository(sharedPG.Pool(), pg.NewTransactor(sharedPG.Pool()))
	tctx := withTenantCtxFromString(ctx, tid.String())

	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		sort := listquery.Sort{Key: "due", Dir: dir}
		var seen []string
		var cursor pagination.Cursor
		for pages := 1; ; pages++ {
			require.LessOrEqual(t, pages, 3, "%v: thirteen reminders at five a page end on the third page", dir)
			page, err := repo.ListFollowUps(tctx, tid, reminder.FollowUpFilter{Mine: member}, sort, cursor, 5)
			require.NoError(t, err)
			require.NotEmpty(t, page.Items, "%v: page %d is empty", dir, pages)
			for _, it := range page.Items {
				seen = append(seen, it.ID().String())
			}
			if pages < 3 {
				require.True(t, page.HasMore, "%v: page %d has more", dir, pages)
			} else {
				require.False(t, page.HasMore, "%v: the last page says it is the last", dir)
				require.Len(t, page.Items, 3)
			}
			if !page.HasMore {
				break
			}
			cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmFollowUps, tid), sort.String(), pagination.ValueTime)
			require.NoError(t, err)
		}
		want := make([]string, 0, 13)
		for i := range 13 {
			k := i + 1
			if dir == listquery.Desc {
				k = 13 - i
			}
			var id string
			require.NoError(t, owner.QueryRow(ctx, `SELECT md5('mp-r' || $1::int)::uuid::text`, k).Scan(&id))
			want = append(want, id)
		}
		require.Equal(t, want, seen, "%v: every reminder once, in order", dir)
	}
}
