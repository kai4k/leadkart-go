//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// Heavy due-time ties across the owner arms and the pool arm (review fix wave 2, F4): the merge orders by (due, id),
// so a page cut that lands inside a tie neither repeats nor skips a reminder, in either direction, whatever the page
// size. Some projections are stale on purpose, so the scope check refills short pages too.
func TestFollowUps_TiesAcrossArmsNeitherRepeatNorSkip(t *testing.T) {
	t.Parallel()
	w := newOwnerWorld(t)
	rng := rand.New(rand.NewSource(7))
	members := make([]string, 6)
	for i := range members {
		members[i] = uuid.NewString()
	}
	scope := append(slices.Clone(members[:4]), crmlead.UnassignedPool)
	inScope := func(o string) bool { return o == "" || slices.Contains(members[:4], o) }
	owners := append(slices.Clone(members), "")
	type lead struct {
		id    crmlead.ID
		owner string
	}
	leads := make([]lead, 0, 14)
	for i := range 14 {
		o := owners[i%len(owners)]
		leads = append(leads, lead{w.lead(t, o, i+1), o})
	}
	type rem struct {
		id  reminder.ID
		due time.Time
	}
	var visible []rem
	for range 260 {
		l := leads[rng.Intn(len(leads))]
		due := w.now.Add(time.Duration(rng.Intn(6)) * time.Minute) // six due times over 260 rows
		projected := l.owner
		if rng.Intn(5) == 0 {
			projected = owners[rng.Intn(len(owners))]
		}
		id := w.remind(t, l.id, projected, due)
		if inScope(l.owner) && inScope(projected) {
			visible = append(visible, rem{id, due})
		}
	}
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		slices.SortFunc(visible, func(a, b rem) int {
			c := a.due.Compare(b.due)
			if c == 0 {
				c = strings.Compare(a.id.String(), b.id.String())
			}
			if dir == listquery.Desc {
				return -c
			}
			return c
		})
		want := make([]reminder.ID, len(visible))
		for i, r := range visible {
			want[i] = r.id
		}
		for _, size := range []int{1, 2, 3, 7} {
			got, _ := w.readSorted(t, scope, listquery.Sort{Key: "due", Dir: dir}, size)
			require.Equal(t, want, got, "dir=%v page size=%d: every visible reminder once, in (due, id) order", dir, size)
		}
	}
}
