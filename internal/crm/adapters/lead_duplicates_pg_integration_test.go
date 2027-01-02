//go:build integration

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
)

// SQL-contract: the caller's own matches come ahead of the row limit, and every other match is counted.
func TestLeadDuplicates_OwnMatchSurvivesManyOthers(t *testing.T) {
	t.Parallel()
	w := newManualLeadWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	me, other := uuid.NewString(), uuid.NewString()
	const others = 55
	var mine string
	for i := range others + 1 {
		creator := other
		if i == 0 {
			creator = me // the oldest lead, so last in the newest-first order
		}
		id, err := w.create.Handle(ctx, command.CreateLeadCommand{TenantID: w.tid, Profile: handProfile(fmt.Sprintf("+9198000%05d", i)), CreatedByMembershipID: creator})
		require.NoError(t, err)
		if i == 0 {
			mine = id.String()
		}
	}
	reader := query.NewLeadDepthReader(w.leads, struct{ query.LeadContactLister }{}, struct{ query.LeadLicenceLister }{}, w.leads)

	got, err := reader.DuplicatesOfDetails(ctx, w.tid, query.DuplicateDetails{Name: "Mahesh Agarwal", City: "Indore"}, []string{me})

	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.Equal(t, mine, got.Items[0].ID)
	require.Equal(t, others, got.HiddenMatches)
}
