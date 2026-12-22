//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The worklist pages to its end in both directions, for the company and for two owners read one at a time and
// merged, with equal due times in the way: every reminder once, in the database's own order of the company read.
func TestReminderRepository_ListFollowUpsPagesBothWays(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(ctx, tid.String())
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	actor, ann, bob, cy := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
	require.NoError(t, err)
	require.NoError(t, leads.Add(tctx, l))
	owners := []string{ann, bob, cy}
	for i := range 12 {
		r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), owners[i%3], actor, now.Add(time.Duration(i/3)*time.Hour), "call", now) // due times tie in threes
		require.NoError(t, err)
		require.NoError(t, reminders.Add(tctx, r))
	}
	walk := func(f reminder.FollowUpFilter, sort listquery.Sort) []string {
		var out []string
		var cursor pagination.Cursor
		for pages := 0; ; pages++ {
			require.Less(t, pages, 20, "the cursor never ends")
			page, err := reminders.ListFollowUps(tctx, tid, f, sort, cursor, 3)
			require.NoError(t, err)
			for _, r := range page.Items {
				out = append(out, r.ID().String())
			}
			if !page.HasMore {
				return out
			}
			cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmFollowUps, tid), sort.String(), pagination.ValueTime)
			require.NoError(t, err)
		}
	}
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		sort := listquery.Sort{Key: "due", Dir: dir}
		whole := walk(reminder.FollowUpFilter{}, sort)
		require.Len(t, whole, 12)
		require.Len(t, slices.Compact(slices.Sorted(slices.Values(whole))), 12, "every reminder once")
		pair := walk(reminder.FollowUpFilter{Owners: []string{ann, bob}}, sort)
		require.Len(t, pair, 8, "two owners' reminders")
		var want []string
		for _, id := range whole {
			if slices.Contains(pair, id) {
				want = append(want, id)
			}
		}
		require.Equal(t, want, pair, "%s: two owners merged are the company's order of the same reminders", sort)
	}
}

// The caller's lead scope narrows the worklist in the database: a rep reads the reminders of their own leads only;
// the unassigned pool's only when the scope names it; an empty scope reads nothing; no scope reads everything. Both
// sorts, and every reminder once.
func TestReminderRepository_ListFollowUpsHonoursTheLeadScope(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(t.Context(), tid.String())
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	actor, ann, bob := uuid.NewString(), uuid.NewString(), uuid.NewString()
	// one lead each for Ann and Bob and one in the pool; every reminder is held by Ann, whoever owns the lead
	byLead := map[string]string{}
	for i, owner := range []string{ann, bob, ""} {
		l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Lead", PhoneE164: fmt.Sprintf("+9198765432%02d", i), City: "Indore", Pincode: "452001"}, actor, now)
		require.NoError(t, err)
		if owner != "" {
			require.NoError(t, l.Assign(owner, actor, "", now))
		}
		require.NoError(t, leads.Add(tctx, l))
		for j := range 2 {
			r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), ann, actor, now.Add(time.Duration(i*2+j)*time.Hour), "call", now)
			require.NoError(t, err)
			r.ProjectLeadOwner(owner) // what the creation path writes from the lead
			require.NoError(t, reminders.Add(tctx, r))
			byLead[r.ID().String()] = map[int]string{0: "ann", 1: "bob", 2: "pool"}[i]
		}
	}
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		for name, tc := range map[string]struct {
			scope []string
			want  []string
		}{
			"no scope":      {nil, []string{"ann", "bob", "pool"}},
			"ann":           {[]string{ann}, []string{"ann"}},
			"bob":           {[]string{bob}, []string{"bob"}},
			"ann and bob":   {[]string{ann, bob}, []string{"ann", "bob"}},
			"ann, the pool": {[]string{ann, crmlead.UnassignedPool}, []string{"ann", "pool"}},
			"the pool only": {[]string{crmlead.UnassignedPool}, []string{"pool"}},
			"an empty one":  {[]string{}, nil},
		} {
			page, err := reminders.ListFollowUps(tctx, tid, reminder.FollowUpFilter{LeadScope: tc.scope}, listquery.Sort{Key: "due", Dir: dir}, pagination.Cursor{}, 50)
			require.NoError(t, err)
			var got []string
			for _, r := range page.Items {
				got = append(got, byLead[r.ID().String()])
			}
			var want []string
			for _, w := range tc.want {
				want = append(want, w, w)
			}
			require.ElementsMatch(t, want, got, "%s, %s: the reminders of the scope's leads, each once", name, dir)
		}
	}
}
