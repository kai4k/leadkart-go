//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn; the
// allocator runs millisecond UPDATEs inside short UoW txs, no long scans.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// The instants the tests issue documents at: inside FY 2026-27 and inside FY 2027-28 on any business
// day offset, and the IST edges of 1 April 2027 (IST is 330 minutes east of UTC).
var (
	inFY2026 = time.Date(2026, time.June, 1, 6, 30, 0, 0, time.UTC)
	inFY2027 = time.Date(2027, time.June, 1, 6, 30, 0, 0, time.UTC)
	ist      = time.FixedZone("IST", 330*60)
)

// tenantCtx returns a context bound to tenantID so a TxScopeTenant UoW tx
// sets app.tenant_id (RLS) when it opens.
func tenantCtx(t *testing.T, tid tenant.ID) context.Context {
	t.Helper()
	return tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
}

// allocate runs one allocation inside a fresh tenant-scoped UoW tx. The UoW
// stashes the pgx.Tx in ctx, which is what the allocator reads.
func allocate(t *testing.T, tx *pg.Transactor, tid tenant.ID, at time.Time, kind invoicenumber.Kind) invoicenumber.Number {
	t.Helper()
	alloc := adapters.NewInvoiceNumberAllocator(sharedPG.Pool(t))
	var got invoicenumber.Number
	err := tx.WithinTx(tenantCtx(t, tid), pg.TxScopeTenant, func(ctx context.Context) error {
		n, aerr := alloc.Allocate(ctx, tid, at, kind)
		got = n
		return aerr
	})
	require.NoError(t, err)
	return got
}

// storePolicy stores p as the tenant's commerce policy replica (version 1).
func storePolicy(t *testing.T, tid tenant.ID, p commercepolicy.Policy) {
	t.Helper()
	repo := adapters.NewPolicyReplicaRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	stored, err := repo.StoreIfNewer(t.Context(), tid, commercepolicy.Versioned{Version: 1, Policy: p})
	require.NoError(t, err)
	require.True(t, stored)
}

// TestInvoiceNumberAllocator_Sequential pins the core gapless contract:
// successive allocations for one (tenant, fy, kind) return 1, 2, 3 … and the
// display string is the canonical INV/26-27/00001 form.
func TestInvoiceNumberAllocator_Sequential(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())

	n1 := allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice)
	n2 := allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice)
	n3 := allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice)

	require.Equal(t, int64(1), n1.Seq())
	require.Equal(t, int64(2), n2.Seq())
	require.Equal(t, int64(3), n3.Seq())
	require.Equal(t, "INV/26-27/00001", n1.String())
	require.Equal(t, "INV/26-27/00003", n3.String())
}

// TestInvoiceNumberAllocator_IndependentPerKindFYTenant asserts each
// (tenant, fy, kind) triple owns an independent counter.
func TestInvoiceNumberAllocator_IndependentPerKindFYTenant(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())
	other := tenant.ID(uuid.NewString())

	require.Equal(t, int64(1), allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice).Seq())
	require.Equal(t, int64(2), allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice).Seq())

	// Different kind, same tenant/fy → own counter starting at 1.
	require.Equal(t, int64(1), allocate(t, tx, tid, inFY2026, invoicenumber.KindCreditNote).Seq())
	// Different FY → own counter.
	require.Equal(t, int64(1), allocate(t, tx, tid, inFY2027, invoicenumber.KindInvoice).Seq())
	// Different tenant → own counter.
	require.Equal(t, int64(1), allocate(t, tx, other, inFY2026, invoicenumber.KindInvoice).Seq())
}

// TestInvoiceNumberAllocator_FinancialYearFromISTBusinessDay pins the year of a document to the
// company's business day (IST by default, no policy stored), never the UTC date: on 1 April from
// 00:00 to 05:30 IST it is still 31 March in UTC, and the document opens the new year's series.
func TestInvoiceNumberAllocator_FinancialYearFromISTBusinessDay(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())

	last := allocate(t, tx, tid, time.Date(2027, time.March, 31, 23, 59, 0, 0, ist), invoicenumber.KindInvoice)
	require.Equal(t, invoicenumber.FinancialYear("2026-27"), last.FinancialYear())

	first := allocate(t, tx, tid, time.Date(2027, time.April, 1, 0, 0, 0, 0, ist), invoicenumber.KindInvoice)
	require.Equal(t, invoicenumber.FinancialYear("2027-28"), first.FinancialYear())
	require.Equal(t, int64(1), first.Seq(), "the new year's series starts at 1")

	early := allocate(t, tx, tid, time.Date(2027, time.April, 1, 5, 29, 0, 0, ist), invoicenumber.KindCreditNote)
	require.Equal(t, invoicenumber.FinancialYear("2027-28"), early.FinancialYear())
}

// TestInvoiceNumberAllocator_FinancialYearFromStoredOffset proves the allocator reads the company's
// stored business-day offset: at offset 0, 1 April 05:29 IST is still 31 March.
func TestInvoiceNumberAllocator_FinancialYearFromStoredOffset(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())
	p := commercepolicy.Default()
	p.Expiry.BusinessDayUTCOffsetMinutes = 0
	storePolicy(t, tid, p)

	n := allocate(t, tx, tid, time.Date(2027, time.April, 1, 5, 29, 0, 0, ist), invoicenumber.KindInvoice)
	require.Equal(t, invoicenumber.FinancialYear("2026-27"), n.FinancialYear(), "at UTC it is still 31 March")
}

// TestInvoiceNumberAllocator_PrintsTheCompanyPrefixesInSixteenCharacters pins S05 / Q3: the number is
// the company's doc.invoice_prefix / doc.credit_note_prefix, the short financial year and a five-digit
// serial, at most 16 characters (CGST Rule 46(b)); a cancellation note prints CN.
func TestInvoiceNumberAllocator_PrintsTheCompanyPrefixesInSixteenCharacters(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())
	p := commercepolicy.Default()
	p.Doc.InvoicePrefix, p.Doc.CreditNotePrefix = "TAX1", "CR"
	storePolicy(t, tid, p)

	for kind, want := range map[invoicenumber.Kind]string{
		invoicenumber.KindInvoice:          "TAX1/26-27/00001",
		invoicenumber.KindCreditNote:       "CR/26-27/00001",
		invoicenumber.KindCancellationNote: "CN/26-27/00001",
	} {
		n := allocate(t, tx, tid, inFY2026, kind)
		require.Equal(t, want, n.String(), kind)
		require.LessOrEqual(t, len(n.String()), commercepolicy.MaxDocumentNumberLength)
	}
	// The default policy prints INV.
	require.Equal(t, "INV/27-28/00001", allocate(t, tx, tenant.ID(uuid.NewString()), inFY2027, invoicenumber.KindInvoice).String())
}

// TestInvoiceNumberAllocator_RollbackIsGapless asserts a rolled-back tx rolls
// back the increment, so the NEXT successful allocation reuses the number —
// gaplessness survives failure (ADR 0063 §3).
func TestInvoiceNumberAllocator_RollbackIsGapless(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))
	tid := tenant.ID(uuid.NewString())

	// First allocation commits → seq 1.
	require.Equal(t, int64(1), allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice).Seq())

	// Second allocation increments to 2 but the tx rolls back.
	sentinel := errors.New("forced rollback")
	var rolledBackSeq int64
	err := tx.WithinTx(tenantCtx(t, tid), pg.TxScopeTenant, func(ctx context.Context) error {
		n, aerr := alloc.Allocate(ctx, tid, inFY2026, invoicenumber.KindInvoice)
		require.NoError(t, aerr)
		rolledBackSeq = n.Seq()
		return sentinel // force rollback
	})
	require.ErrorIs(t, err, sentinel)
	require.Equal(t, int64(2), rolledBackSeq) // saw 2 inside the doomed tx

	// Next committed allocation reuses 2 — no gap.
	require.Equal(t, int64(2), allocate(t, tx, tid, inFY2026, invoicenumber.KindInvoice).Seq())
}

// TestInvoiceNumberAllocator_RequiresTx asserts Allocate refuses to run
// outside a UoW tx (allocating without a tx would leak numbers on rollback).
func TestInvoiceNumberAllocator_RequiresTx(t *testing.T) {
	t.Parallel()
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))
	_, err := alloc.Allocate(t.Context(), tenant.ID(uuid.NewString()), inFY2026, invoicenumber.KindInvoice)
	require.ErrorIs(t, err, adapters.ErrNoTx)
}
