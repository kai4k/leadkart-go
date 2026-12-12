//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:no-synctest — real Postgres round trips; virtual time cannot model them.
// arch-test:parallel-safe — the test mints FRESH tenant and import ids and the table is RLS-scoped.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// GET /data-completeness counts the rows that wait OPEN in the import inbox, per kind (customer accounts
// included): a dismissed row and a row its key's claim resolved are not counted, and the count of a
// kind is the inbox list's open rows of that kind. Another company's rows are never counted.
//
// SQL-contract: CountOpenInboxRowsByKind against ListInboxRowsPage (status open, one kind).
func TestCompletenessCounts_Imports_OpenInboxRowsPerKind(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	imp := uuid.NewString()
	r.holdRows(t, imp, bulkimport.KindProducts, held("P1", `{"source_key":"P1"}`), held("P2", `{"source_key":"P2"}`), held("P3", `{"source_key":"P3"}`))
	r.holdRows(t, imp, bulkimport.KindCustomerAccounts, held("OB1", `{"source_key":"OB1"}`))
	r.holdRows(t, imp, bulkimport.KindSuppliers, held("S1", `{"source_key":"S1"}`))
	dismissed := r.open(t, bulkimport.KindProducts, "P2")[0]
	require.NoError(t, r.rows.UpdateByID(t.Context(), r.tid, dismissed.ID(), func(row *inbox.Row) (bool, error) {
		return true, row.Dismiss("Duplicate", importlog.Actor{MembershipID: membership.ID(uuid.NewString())}, t0.Add(time.Minute))
	}))
	require.NoError(t, r.claimKeys(t, uuid.NewString(), bulkimport.KindSuppliers, map[string]string{"S1": uuid.NewString()}))
	other := newLedgerRig(t)
	other.holdRows(t, uuid.NewString(), bulkimport.KindBatches, held("B1", `{"source_key":"B1"}`))

	counter := adapters.NewToFixCounts(importsPool(t), r.tx)
	got, err := counter.ToFix(t.Context(), tenancy.ID(r.tid.String()))
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"products": 2, "customer_accounts": 1}, got)

	for kind, n := range got {
		open, err := r.rows.ListByFilter(t.Context(), r.tid, inbox.Filter{Kinds: []string{kind}, Status: inbox.StatusOpen}, pagination.Cursor{}, 50)
		require.NoError(t, err)
		require.Len(t, open, int(n), kind)
	}
}
