//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"fmt"
	"slices"
	"strings"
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

// AC3b fix wave 3 (N4): the reminders of a search that found more than adapters.MaxLeadSeeks leads (one read over them) are the same reminders,
// in the same order, as the seek per lead answers: both sides of the cap, with owners named and with "mine", both sorts, paged to the end.
func TestFollowUps_ALeadSearchOfManyLeadsAnswersWhatSeeksPerLeadAnswer(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	tid := tenant.ID(ids.NewV7().String())
	tctx := withTenantCtxFromString(t.Context(), tid.String())
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	actor, ann, bob, cy := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	owners := []string{ann, bob, cy}

	type held struct{ id, lead, owner string }
	var all []held
	var leadIDs []string
	for i := range 30 {
		l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Lead", PhoneE164: fmt.Sprintf("+9198765%05d", i), City: "Indore", Pincode: "452001"}, actor, now)
		require.NoError(t, err)
		require.NoError(t, leads.Add(tctx, l))
		leadIDs = append(leadIDs, l.ID().String())
		for j := range 3 {
			owner := owners[(i+j)%3]
			r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), owner, actor, now.Add(time.Duration((i+j)%5)*time.Hour), "call", now) // due times tie
			require.NoError(t, err)
			require.NoError(t, reminders.Add(tctx, r))
			all = append(all, held{r.ID().String(), l.ID().String(), owner})
		}
	}
	walk := func(f reminder.FollowUpFilter, sort listquery.Sort) []string {
		var out []string
		var cursor pagination.Cursor
		for pages := 0; ; pages++ {
			require.Less(t, pages, 60, "the cursor never ends")
			page, err := reminders.ListFollowUps(tctx, tid, f, sort, cursor, 4)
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
	for _, n := range []int{adapters.MaxLeadSeeks, adapters.MaxLeadSeeks + 1, 30} {
		for _, c := range []struct {
			name string
			over reminder.FollowUpFilter
			has  func(held) bool
		}{
			{"no owner", reminder.FollowUpFilter{}, func(held) bool { return true }},
			{"two owners", reminder.FollowUpFilter{Owners: []string{ann, bob}}, func(h held) bool { return h.owner != cy }},
			{"mine", reminder.FollowUpFilter{Mine: cy}, func(h held) bool { return h.owner == cy }},
		} {
			for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
				f := c.over
				f.LeadIDs = leadIDs[:n]
				// the reminders asked for, in the sort's order: due time, then id
				due := map[string]time.Time{}
				for i, h := range all {
					due[h.id] = now.Add(time.Duration((i/3+i%3)%5) * time.Hour)
				}
				var want []string
				for _, h := range all {
					if slices.Contains(f.LeadIDs, h.lead) && c.has(h) {
						want = append(want, h.id)
					}
				}
				slices.SortFunc(want, func(a, b string) int {
					x := due[a].Compare(due[b])
					if x == 0 {
						x = strings.Compare(a, b)
					}
					if dir == listquery.Desc {
						return -x
					}
					return x
				})
				require.Equal(t, want, walk(f, listquery.Sort{Key: "due", Dir: dir}), "%d leads, %s, %s", n, c.name, dir)
			}
		}
	}
}
