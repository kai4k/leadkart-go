//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest/seeddb"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// "My reminders" is two reads (the ones assigned to the member, the ones held for them), merged on the (due, id) keyset
// and de-duplicated: paged through, every reminder appears once, in order, a page that ends the list says so, and no
// page is empty. The seed has five in each arm and three in both, the last three (read by both arms, counted once: six rows read, three reminders, the end of the list).
func TestFollowUps_MineIsPagedAcrossBothArms(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	q := seeddb.New(owner)
	require.NoError(t, q.SeedReplicaRole(ctx))
	require.NoError(t, q.SeedMinePagingReminders(ctx))
	tid := tenancy.ID(crmtest.SeedUUID("mp").String())
	member := crmtest.SeedUUID("mp-member").String()
	repo := adapters.NewReminderRepository(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t)))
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
			want = append(want, crmtest.SeedUUID("mp-r"+strconv.Itoa(k)).String())
		}
		require.Equal(t, want, seen, "%v: every reminder once, in order", dir)
	}
}
