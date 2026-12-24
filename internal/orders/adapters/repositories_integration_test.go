//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn; each
// case is a handful of short tenant-scoped txs, no long scans.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

func sampleLineItem() quotation.LineItem {
	return quotation.LineItem{
		ProductID:     uuid.NewString(),
		SKU:           "SKU-001",
		Description:   "Paracetamol 500mg",
		Quantity:      10,
		UnitMrpPaise:  10000,
		UnitSalePaise: 9000,
		GstRateBps:    500,
		HSN:           "30049099",
	}
}

// gstLine is ten units at salePaise with the given rate and HSN.
func gstLine(salePaise int64, rateBps int32, hsn string) quotation.LineItem {
	li := sampleLineItem()
	li.UnitSalePaise, li.GstRateBps, li.HSN = salePaise, rateBps, hsn
	return li
}

// TestQuotationRepository_RoundTrip pins JSONB revision survival through
// Add → GetByID.
func TestQuotationRepository_RoundTrip(t *testing.T) {
	t.Parallel()
	repo := adapters.NewQuotationRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	q, err := quotation.New(quotation.NewInput{NumberSeq: nextDocSeq(),
		ID:                    quotation.ID(uuid.NewString()),
		TenantID:              tid,
		CustomerLeadID:        quotation.CustomerLeadID(uuid.NewString()),
		InitialItems:          []quotation.LineItem{sampleLineItem()},
		InitialNote:           "first quote",
		CreatedByMembershipID: actor,
		Now:                   nowUTC(),
		TaxBasis:              quotationtest.Within,
	})
	require.NoError(t, err)

	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	require.NoError(t, repo.Add(ctx, q))

	got, err := repo.GetByID(t.Context(), tid, q.ID())
	require.NoError(t, err)
	require.Equal(t, q.ID(), got.ID())
	require.Equal(t, quotation.StateDraft, got.State())
	require.Len(t, got.CurrentRevision().Items, 1)
	require.Equal(t, "SKU-001", got.CurrentRevision().Items[0].SKU)
	require.Equal(t, int32(10), got.CurrentRevision().Items[0].Quantity)
}

// newApprovedOrder builds + persists an Order (state quotation_approved).
func newApprovedOrder(t *testing.T, repo *adapters.OrderRepository, tid tenancy.ID, actor memberid.ID) *order.Order {
	t.Helper()
	o, err := order.New(order.NewInput{NumberSeq: nextDocSeq(),
		ID:                    order.ID(uuid.NewString()),
		TenantID:              tid,
		ApprovedQuotationID:   quotation.ID(uuid.NewString()),
		CustomerLeadID:        quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems:        []quotation.LineItem{sampleLineItem()},
		CreatedByMembershipID: actor,
		Now:                   nowUTC(),
		TaxRule:               gsttax.Sales{},
		TaxBasis:              quotationtest.Within,
	})
	require.NoError(t, err)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	require.NoError(t, repo.Add(ctx, o))
	return o
}

// TestOrderRepository_RoundTripAndUpdate pins Add, JSONB item survival, and the
// UpdateFn lifecycle transition persisting through GetByID.
func TestOrderRepository_RoundTripAndUpdate(t *testing.T) {
	t.Parallel()
	repo := adapters.NewOrderRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	o := newApprovedOrder(t, repo, tid, actor)

	got, err := repo.GetByID(t.Context(), tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, got.State())
	require.Len(t, got.ConfirmedItems(), 1)
	require.Positive(t, got.GrandTotalPaise())

	// Advance quotation_approved → token_paid via the UpdateFn, by the receipt that paid the token.
	ref := storedToken(t, tid, o.ID())
	err = repo.UpdateByID(t.Context(), tid, o.ID(), func(ord *order.Order) (bool, error) {
		if terr := ord.RecordToken(ref, actor, nowUTC()); terr != nil {
			return false, terr
		}
		return true, nil
	})
	require.NoError(t, err)

	got, err = repo.GetByID(t.Context(), tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateTokenPaid, got.State())
}

// PUR-I26: a quotation revision keeps its place of supply and its lines their HSN (the jsonb
// revision), and the order made from it keeps the basis and the totals by head (columns).
func TestSalesGST_BasisAndHeadsRoundTrip(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	quotes, orders := adapters.NewQuotationRepository(pool, tx), adapters.NewOrderRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	item := sampleLineItem()
	item.HSN = "30049099"
	basis := quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}

	q, err := quotation.New(quotation.NewInput{NumberSeq: nextDocSeq(), ID: quotation.ID(uuid.NewString()), TenantID: tid,
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()), InitialItems: []quotation.LineItem{item},
		CreatedByMembershipID: actor, Now: nowUTC(), TaxBasis: basis})
	require.NoError(t, err)
	require.NoError(t, quotes.Add(ctx, q))
	gotQ, err := quotes.GetByID(t.Context(), tid, q.ID())
	require.NoError(t, err)
	require.Equal(t, basis, gotQ.CurrentRevision().TaxBasis)
	require.Equal(t, "30049099", gotQ.CurrentRevision().Items[0].HSN)

	o, err := order.New(order.NewInput{NumberSeq: nextDocSeq(), ID: order.ID(uuid.NewString()), TenantID: tid,
		ApprovedQuotationID: q.ID(), CustomerLeadID: q.CustomerLeadID(), ConfirmedItems: []quotation.LineItem{item},
		CreatedByMembershipID: actor, Now: nowUTC(), TaxBasis: basis, TaxRule: gsttax.Sales{}})
	require.NoError(t, err)
	require.NoError(t, orders.Add(ctx, o))
	gotO, err := orders.GetByID(t.Context(), tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, o.Totals(), gotO.Totals())
	require.Equal(t, "27", gotO.TaxBasis().PlaceOfSupply)
	require.Equal(t, "29", gotO.TaxBasis().CompanyState)
	require.Positive(t, gotO.Totals().Tax.IGST)
	require.Zero(t, gotO.Totals().Tax.CGST+gotO.Totals().Tax.SGST)
	require.Equal(t, "30049099", gotO.ConfirmedItems()[0].HSN)
}

// TestOrderRepository_CancelDrainsOutbox pins that Cancel persists + the
// CancelledEvent drains to the shared outbox without error (the wire mapping
// path), leaving the order terminal.
func TestOrderRepository_CancelDrainsOutbox(t *testing.T) {
	t.Parallel()
	repo := adapters.NewOrderRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	o := newApprovedOrder(t, repo, tid, actor)

	err := repo.UpdateByID(t.Context(), tid, o.ID(), func(ord *order.Order) (bool, error) {
		if cerr := ord.Cancel("customer withdrew", "", nil, actor, "", nowUTC()); cerr != nil {
			return false, cerr
		}
		return true, nil
	})
	require.NoError(t, err)

	got, err := repo.GetByID(t.Context(), tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateCancelled, got.State())
	require.Equal(t, "customer withdrew", got.CancellationReason())
}

// TestInvoiceRepository_AllocatedNumberRoundTrip pins the allocator→invoice
// path: a gapless number is allocated in-tx, the invoice persists, and
// GetByOrderID rebuilds the number; a second invoice for the order is rejected.
func TestInvoiceRepository_AllocatedNumberRoundTrip(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))
	repo := adapters.NewInvoiceRepository(ordersPool(t), tx)
	orderRepo := adapters.NewOrderRepository(ordersPool(t), tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	// invoices.order_id now FKs orders.orders — seed the parent order.
	orderID := newApprovedOrder(t, orderRepo, tid, actor).ID()
	at := nowUTC()

	var inv *invoice.Invoice
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	err := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		num, aerr := alloc.Allocate(ctx, tid, at, invoicenumber.KindInvoice)
		if aerr != nil {
			return aerr
		}
		built, berr := invoice.New(invoice.NewInput{
			Seller:    invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
			TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			ID:       invoice.ID(uuid.NewString()),
			TenantID: tid,
			OrderID:  orderID,
			Buyer:    invoice.Buyer{LeadID: uuid.NewString(), Name: "City Medicos"},
			Number:   num,
			// 10 x 90.01 = 900.10 between states at 18%: IGST 162.02 (162.018), 1062.12 rounded to 1062 (-0.12);
			// every head, the round-off, the place of supply and the per-HSN summary round-trip
			LineItems: []quotation.LineItem{gstLine(9001, 1800, "30049099")},
			TaxBasis:  quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true},
			Totals: quotation.Totals{SubtotalPaise: 90010, Tax: quotation.Tax{IGST: 16202}, RoundOffPaise: -12,
				GrandTotalPaise: 106200},
			TaxRule:  gsttax.Sales{},
			IssuedAt: nowUTC(),
			Issuer:   invoice.Issuer{MembershipID: actor},
		})
		if berr != nil {
			return berr
		}
		inv = built
		return repo.Add(ctx, built)
	})
	require.NoError(t, err)

	got, err := repo.GetByOrderID(t.Context(), tid, orderID)
	require.NoError(t, err)
	require.Equal(t, inv.ID(), got.ID())
	require.Equal(t, int64(1), got.Number().Seq())
	require.Equal(t, invoicenumber.KindInvoice, got.Number().Kind())
	require.Equal(t, inv.Number().String(), got.Number().String(), "the printed number reads back as stored")
	require.LessOrEqual(t, len(got.Number().String()), commercepolicy.MaxDocumentNumberLength)
	require.Equal(t, inv.Totals(), got.Totals(), "PUR-I26: the heads and the round-off are stored")
	require.Equal(t, inv.TaxBasis(), got.TaxBasis(), "PUR-I26: the place of supply is stored")
	require.Equal(t, []invoice.TaxLine{{HSNCode: "30049099", UQC: invoice.UQCPacks, Quantity: 10, GSTRateBps: 1800, TaxableValuePaise: 90010, IGSTPaise: 16202, TaxAmountPaise: 16202}},
		got.TaxLines(), "the per-HSN summary is stored with its heads")

	// Second invoice for the same order is rejected.
	dupErr := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		num, aerr := alloc.Allocate(ctx, tid, at, invoicenumber.KindInvoice)
		require.NoError(t, aerr)
		dup, berr := invoice.New(invoice.NewInput{
			Seller:    invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
			TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			ID: invoice.ID(uuid.NewString()), TenantID: tid, OrderID: orderID, Number: num,
			Buyer:     invoice.Buyer{LeadID: uuid.NewString(), Name: "City Medicos"},
			LineItems: []quotation.LineItem{gstLine(1, 0, "3004")},
			Totals:    quotation.Totals{SubtotalPaise: 10, GrandTotalPaise: 10}, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within, IssuedAt: nowUTC(), Issuer: invoice.Issuer{MembershipID: actor},
		})
		require.NoError(t, berr)
		return repo.Add(ctx, dup)
	})
	require.ErrorIs(t, dupErr, invoice.ErrAlreadyExistsForOrder)
}

// TestPaymentRepository_AddListAndDuplicateRef pins append + list + the
// external-reference idempotency 23505 mapping.
func TestPaymentRepository_AddListAndDuplicateRef(t *testing.T) {
	t.Parallel()
	repo := adapters.NewPaymentRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	orderID := newApprovedOrder(t, adapters.NewOrderRepository(ordersPool(t), pg.NewTransactor(ordersPool(t))), tid, actor).ID()
	ref := "UTR-" + uuid.NewString()

	mk := func(ref string) *payment.Payment {
		p, err := payment.New(payment.NewInput{
			ID:                   payment.ID(uuid.NewString()),
			TenantID:             tid,
			OrderID:              orderID,
			Kind:                 payment.KindRefund,
			Method:               payment.MethodUPI,
			AmountPaise:          25000,
			ExternalReference:    ref,
			ReceivedAt:           nowUTC(),
			RecordedAt:           nowUTC(),
			RecordedByMembership: actor,
		})
		require.NoError(t, err)
		return p
	}

	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	require.NoError(t, repo.Add(ctx, mk(ref)))

	list, err := repo.ListByOrder(t.Context(), tid, orderID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, int64(25000), list[0].AmountPaise())

	// Same external reference → idempotency rejection.
	require.ErrorIs(t, repo.Add(ctx, mk(ref)), payment.ErrAlreadyExistsForExternalReference)
}

// TestPaymentRepository_RefusesAPaymentForAnUnknownOrder: a payment reads its customer from its order, so a payment for
// an order the company does not have is refused with order.ErrNotFound and nothing is written. The database's own
// foreign-key refusal is pinned by TestPaymentsForeignKey_RefusesARowForAnUnknownOrder.
func TestPaymentRepository_RefusesAPaymentForAnUnknownOrder(t *testing.T) {
	t.Parallel()
	repo := adapters.NewPaymentRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	orderID := order.ID(uuid.NewString())

	p, err := payment.New(payment.NewInput{
		ID:                   payment.ID(uuid.NewString()),
		TenantID:             tid,
		OrderID:              orderID,
		Kind:                 payment.KindRefund,
		Method:               payment.MethodUPI,
		AmountPaise:          25000,
		ReceivedAt:           nowUTC(),
		RecordedAt:           nowUTC(),
		RecordedByMembership: actor,
	})
	require.NoError(t, err)

	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	require.ErrorIs(t, repo.Add(ctx, p), order.ErrNotFound)

	list, err := repo.ListByOrder(ctx, tid, orderID)
	require.NoError(t, err)
	require.Empty(t, list)
	_, err = repo.GetByID(ctx, tid, p.ID())
	require.ErrorIs(t, err, payment.ErrNotFound)
}

// The advance judged at confirm and its waiver survive the store, and an unconfirmed order carries none.
func TestOrderRepository_RoundTripsTheAdvance(t *testing.T) {
	t.Parallel()
	repo := adapters.NewOrderRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	o := newApprovedOrder(t, repo, tid, actor)

	got, err := repo.GetByID(t.Context(), tid, o.ID())
	require.NoError(t, err)
	require.Nil(t, got.AdvanceRequiredPaise())
	require.False(t, got.AdvanceWaived())

	err = repo.UpdateByID(t.Context(), tid, o.ID(), func(ord *order.Order) (bool, error) {
		if oerr := ord.RecordCreditOverride(actor, "trusted stockist", nowUTC()); oerr != nil {
			return false, oerr
		}
		return true, ord.Confirm(order.ConfirmInput{Actor: actor, Now: nowUTC(), ReservationRequestID: uuid.NewString(), AdvanceRequiredPaise: 25000, Waive: true})
	})
	require.NoError(t, err)

	got, err = repo.GetByID(t.Context(), tid, o.ID())
	require.NoError(t, err)
	require.NotNil(t, got.AdvanceRequiredPaise())
	require.Equal(t, int64(25000), *got.AdvanceRequiredPaise())
	require.True(t, got.AdvanceWaived())
}
