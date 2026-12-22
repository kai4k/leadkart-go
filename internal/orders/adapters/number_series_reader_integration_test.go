//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn; short
// tenant-scoped txs only.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// Review I1 / m1: a prefix change is judged against what each company series printed this financial
// year: its last serial and every prefix it printed. The cancellation notes' fixed CN is not a
// company series, and another year or another company is not counted.
func TestNumberSeriesReader_ReadsTheLastSerialAndThePrintedPrefixesOfTheYear(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	notes := adapters.NewCreditNoteRepository(pool, tx)
	replica := adapters.NewPolicyReplicaRepository(pool, tx)
	reader := adapters.NewNumberSeriesReader(pool, tx)
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())

	invID := seedInvoiceGraph(t, tx, tid, actor) // INV/26-27/00001
	require.NoError(t, mintNote(t, tx, notes, tid, invID, invoicenumber.KindCreditNote, 1000))
	require.NoError(t, mintNote(t, tx, notes, tid, invID, invoicenumber.KindCancellationNote, 1000))
	p := commercepolicy.Default()
	p.Doc.InvoicePrefix = "TAX"
	_, err := replica.StoreIfNewer(t.Context(), tid, commercepolicy.Versioned{Version: 1, Policy: p})
	require.NoError(t, err)
	seedInvoiceGraph(t, tx, tid, actor) // TAX/26-27/00002
	seedInvoiceGraph(t, tx, tenant.ID(uuid.NewString()), actor)

	got, err := reader.IssuedInYear(t.Context(), tid, "2026-27")
	require.NoError(t, err)
	require.Equal(t, commercepolicy.IssuedSeries{
		InvoiceLastSerial: 2, CreditNoteLastSerial: 1,
		InvoicePrefixes: []string{"INV", "TAX"}, CreditNotePrefixes: []string{"CDN"},
	}, got)

	other, err := reader.IssuedInYear(t.Context(), tid, "2025-26")
	require.NoError(t, err)
	require.Equal(t, commercepolicy.IssuedSeries{}, other)
}
