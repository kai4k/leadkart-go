//go:build integration

// arch-test:no-timeout-needed — per-test fresh tenant on leadkart-testdb; package-level
// `task ci:test:int -timeout=15m` bounds execution.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

func TestConsignmentNoteReader_RegisterNarrowsByPeriodScopeAndLateness(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewConsignmentNoteRepository(pool, tx)
	reader := adapters.NewConsignmentNoteReader(pool, tx)
	tid := tenancy.ID(ids.NewV7().String())
	base := nowUTC()
	mine, theirs := ids.NewV7().String(), ids.NewV7().String()

	add := func(tid tenancy.ID, lead string, at time.Time, expected *time.Time) string {
		cn, err := consignmentnote.New(consignmentnote.NewInput{
			ID: consignmentnote.ID(ids.NewV7().String()), TenantID: tid, OrderID: consignmentnote.OrderID(ids.NewV7().String()),
			CustomerLeadID: consignmentnote.LeadID(lead), CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 500,
			ExpectedDeliveryAt: expected, CreatedByMembershipID: memberid.ID(ids.NewV7().String()), Now: at,
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), cn))
		return cn.ID().String()
	}
	due := base.Add(24 * time.Hour)
	first := add(tid, mine, base, &due)
	second := add(tid, theirs, base.Add(time.Hour), nil)
	add(tid, mine, base.Add(48*time.Hour), nil) // after the period
	add(tenancy.ID(ids.NewV7().String()), mine, base, nil)

	read := func(f query.RegisterFilter) []string {
		t.Helper()
		f.From, f.Before, f.Limit = base, base.Add(24*time.Hour), 10
		notes, err := reader.RegisterNotes(t.Context(), tid, f)
		require.NoError(t, err)
		out := []string{}
		for _, n := range notes {
			out = append(out, n.ID)
		}
		return out
	}

	require.Equal(t, []string{first, second}, read(query.RegisterFilter{Now: base}), "oldest first, this company and period only")
	require.Equal(t, []string{first}, read(query.RegisterFilter{Now: base, Leads: query.LeadFilter{Restricted: true, IDs: []string{mine}}}))
	require.Empty(t, read(query.RegisterFilter{Now: base, LateOnly: true}))
	require.Equal(t, []string{first}, read(query.RegisterFilter{Now: base.Add(72 * time.Hour), LateOnly: true}))
}
