//go:build integration

// arch-test:no-timeout-needed — repoFixture bounds the database start itself.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// Every sort the users list offers pages through the whole list in one stable order, in both directions.
func TestMembershipRepository_ListForTenantPageFiltered_EverySortPagesTheWholeList(t *testing.T) {
	t.Parallel()
	w := seedStateWorld(t)
	for _, sort := range []membership.SortField{membership.SortAdded, membership.SortName, membership.SortJoinedOn} {
		for _, asc := range []bool{true, false} {
			f := membership.ListFilter{Status: membership.FilterAll, Sort: sort, Ascending: asc}
			all := w.ids(t, f)
			require.Len(t, all, 5, "%s asc=%v", sort, asc)
			var paged []memberid.ID
			for after := ""; len(paged) <= len(all); {
				rows, err := w.repo.ListForTenantPageFiltered(w.ctx, w.tn, f, after, 2)
				require.NoError(t, err, "%s asc=%v", sort, asc)
				if len(rows) == 0 {
					break
				}
				for _, m := range rows {
					paged = append(paged, m.ID())
				}
				after = rows[len(rows)-1].ID().String()
			}
			require.Equal(t, all, paged, "%s asc=%v", sort, asc)
		}
	}
}
