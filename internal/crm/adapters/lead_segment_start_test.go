package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
)

// A walk that spends its budget exactly where one segment ends issues the start of the next as its cursor (review I1): it must open, under the list's own
// binding and the sort's own kind, for every nullable sort and in both directions, or the client that keeps asking while has_more is true meets a 400.
func TestLeadWalks_ASegmentStartCursorOpensUnderEveryNullableSort(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	bind := pagination.BindTenant(pagination.ListCrmLeads, tid)
	starts := adapters.LeadSegmentStarts()
	require.Len(t, starts, 3, "the sorts with a null segment")
	for sort, cs := range starts {
		for i, c := range cs {
			c.Key = sort
			sealed, err := pagination.Encode(c, bind)
			require.NoError(t, err, "%s #%d", sort, i)
			_, err = pagination.DecodeFor(sealed, bind, sort, pagination.ValueTime.Nullable())
			require.NoError(t, err, "%s #%d: the cursor at the start of a segment opens", sort, i)
		}
	}
}
