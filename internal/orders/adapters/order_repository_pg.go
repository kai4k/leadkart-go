package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// OrderRepository is the pgx/sqlc-backed [order.Repository]. Tenant-scoped via
// RLS. Domain↔row mapping lives here.
type OrderRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewOrderRepository wires the repository.
func NewOrderRepository(pool *pgxpool.Pool, tx *pg.Transactor) *OrderRepository {
	return &OrderRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ order.Repository = (*OrderRepository)(nil)

// Add persists a new Order + drains its events. Joins a surrounding UoW tx
// when ctx carries one; else opens its own under tenant scope.
func (r *OrderRepository) Add(ctx context.Context, o *order.Order) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, o)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(o.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, o)
	})
}

func (r *OrderRepository) addOnTx(ctx context.Context, tx pgx.Tx, o *order.Order) error {
	params, err := insertOrderParams(o)
	if err != nil {
		return err
	}
	if err := r.q.WithTx(tx).InsertOrder(ctx, params); err != nil {
		return fmt.Errorf("orders repo: insert order: %w", err)
	}
	return drainOrderEvents(ctx, tx, o)
}

// GetByID returns the order or [order.ErrNotFound], tenant-scoped. Joins the transaction in
// ctx when there is one.
func (r *OrderRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id order.ID) (*order.Order, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse order id %q: %w", id, err)
	}
	var out *order.Order
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetOrderByID(ctx, pgconv.PgUUID(lid))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return order.ErrNotFound
			}
			return fmt.Errorf("orders repo: get order: %w", gerr)
		}
		hydrated, herr := orderRowToAggregate(row)
		if herr != nil {
			return herr
		}
		out = hydrated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetByIDs returns the orders of ids in the tenant, in id order, in one read. Joins the transaction in
// ctx when there is one.
func (r *OrderRepository) GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []order.ID) ([]*order.Order, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	list := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, perr := parseUUID("order id", id.String())
		if perr != nil {
			return nil, perr
		}
		list = append(list, u)
	}
	var out []*order.Order
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, gerr := r.q.WithTx(tx).GetOrdersByIDs(ctx, db.GetOrdersByIDsParams{TenantID: tid, Ids: list})
		if gerr != nil {
			return fmt.Errorf("orders repo: get orders: %w", gerr)
		}
		for _, row := range rows {
			o, herr := orderRowToAggregate(row)
			if herr != nil {
				return herr
			}
			out = append(out, o)
		}
		return nil
	})
	return out, err
}

// UpdateByID runs the UpdateFn against a row-locked order.
func (r *OrderRepository) UpdateByID(
	ctx context.Context, tenantID tenancy.ID, id order.ID,
	mutator func(*order.Order) (bool, error),
) error {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("orders repo: parse order id %q: %w", id, err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetOrderByIDForUpdate(ctx, pgconv.PgUUID(lid))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return order.ErrNotFound
			}
			return fmt.Errorf("orders repo: lock order: %w", gerr)
		}
		agg, herr := orderRowToAggregate(row)
		if herr != nil {
			return herr
		}
		persist, merr := mutator(agg)
		if merr != nil {
			return merr
		}
		if !persist {
			_ = agg.PullEvents()
			return nil
		}
		params, perr := updateOrderParams(agg)
		if perr != nil {
			return perr
		}
		if err := r.q.WithTx(tx).UpdateOrder(ctx, params); err != nil {
			return fmt.Errorf("orders repo: update order: %w", err)
		}
		if agg.State() == order.StateCancelled {
			if err := oweBounceCharges(ctx, tx, row.TenantID, row.ID); err != nil {
				return err
			}
		}
		return drainOrderEvents(ctx, tx, agg)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// ----- mappers --------------------------------------------------------------

func insertOrderParams(o *order.Order) (db.InsertOrderParams, error) {
	oid, err := uuid.Parse(o.ID().String())
	if err != nil {
		return db.InsertOrderParams{}, fmt.Errorf("orders repo: parse order id: %w", err)
	}
	tid, err := uuid.Parse(o.TenantID().String())
	if err != nil {
		return db.InsertOrderParams{}, fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	quoteID, err := uuid.Parse(o.ApprovedQuotationID().String())
	if err != nil {
		return db.InsertOrderParams{}, fmt.Errorf("orders repo: parse approved_quotation_id: %w", err)
	}
	lead, err := uuid.Parse(o.CustomerLeadID().String())
	if err != nil {
		return db.InsertOrderParams{}, fmt.Errorf("orders repo: parse customer_lead_id: %w", err)
	}
	items, err := marshalLineItems(o.ConfirmedItems())
	if err != nil {
		return db.InsertOrderParams{}, err
	}
	createdBy, err := uuid.Parse(o.CreatedByMembershipID().String())
	if err != nil {
		return db.InsertOrderParams{}, fmt.Errorf("orders repo: parse created_by: %w", err)
	}
	seller, err := uuid.Parse(o.SellerMembershipID().String())
	if err != nil {
		return db.InsertOrderParams{}, fmt.Errorf("orders repo: parse seller: %w", err)
	}
	shortfalls, _, err := stockDocs(o)
	if err != nil {
		return db.InsertOrderParams{}, err
	}
	return db.InsertOrderParams{
		CreditTermsDays:              termsToPg(o.CreditTermsDays()),
		CreditOverrideByMembershipID: overrideByToPg(o),
		CreditOverrideReason:         overrideReasonToPg(o),
		CreditOverrideAt:             pgconv.PgTimestampPtr(overrideAt(o)),
		AdvanceRequiredPaise:         o.AdvanceRequiredPaise(),
		StockState:                   string(o.StockState()),
		StockRequestedAt:             pgconv.PgTimestampPtr(o.StockRequestedAt()),
		StockRequestedByMembershipID: pgUUIDFromStringOrNull(o.StockRequestedBy().String()),
		StockShortfalls:              shortfalls,
		BackorderOfOrderID:           pgUUIDFromStringOrNull(o.BackorderOf().String()),
		ID:                           pgconv.PgUUID(oid),
		TenantID:                     pgconv.PgUUID(tid),
		ApprovedQuotationID:          pgconv.PgUUID(quoteID),
		CustomerLeadID:               pgconv.PgUUID(lead),
		State:                        o.State().String(),
		ConfirmedItems:               items,
		SubtotalPaise:                o.SubtotalPaise(),
		TaxPaise:                     o.TaxPaise(),
		GrandTotalPaise:              o.GrandTotalPaise(),
		InvoiceID:                    pgUUIDFromStringOrNull(o.InvoiceID()),
		ConsignmentNoteID:            pgUUIDFromStringOrNull(o.ConsignmentNoteID()),
		ConfirmedAt:                  pgconv.PgTimestampPtr(o.ConfirmedAt()),
		PackedAt:                     pgconv.PgTimestampPtr(o.PackedAt()),
		InvoicedAt:                   pgconv.PgTimestampPtr(o.InvoicedAt()),
		DispatchedAt:                 pgconv.PgTimestampPtr(o.DispatchedAt()),
		DeliveredAt:                  pgconv.PgTimestampPtr(o.DeliveredAt()),
		CompletedAt:                  pgconv.PgTimestampPtr(o.CompletedAt()),
		CancelledAt:                  pgconv.PgTimestampPtr(o.CancelledAt()),
		CancellationReason:           o.CancellationReason(),
		CreatedAt:                    pgconv.PgRequiredTimestamp(o.CreatedAt()),
		CreatedByMembershipID:        pgconv.PgUUID(createdBy),
		NumberSeq:                    o.NumberSeq(),
		SellerMembershipID:           pgconv.PgUUID(seller),
		CompanyStateCode:             o.TaxBasis().CompanyState,
		PlaceOfSupply:                o.TaxBasis().PlaceOfSupply,
		RoundOffRule:                 o.TaxBasis().RoundOff,
		CgstPaise:                    o.Totals().Tax.CGST,
		SgstPaise:                    o.Totals().Tax.SGST,
		IgstPaise:                    o.Totals().Tax.IGST,
		RoundOffPaise:                o.Totals().RoundOffPaise,
	}, nil
}

// salesTax rebuilds a stored document's basis and totals. The basis is stored whole (both states and
// the round-off rule the document was made under, GOR-M16), never inferred from its figures.
func salesTax(basis quotation.TaxBasis, subtotal, cgst, sgst, igst, roundOff, grand int64) (quotation.TaxBasis, quotation.Totals) {
	return basis, quotation.Totals{SubtotalPaise: subtotal, Tax: quotation.Tax{CGST: cgst, SGST: sgst, IGST: igst}, RoundOffPaise: roundOff, GrandTotalPaise: grand}
}

func updateOrderParams(o *order.Order) (db.UpdateOrderParams, error) {
	oid, err := uuid.Parse(o.ID().String())
	if err != nil {
		return db.UpdateOrderParams{}, fmt.Errorf("orders repo: parse order id: %w", err)
	}
	receipt, payment, err := tokenRefToPg(o)
	if err != nil {
		return db.UpdateOrderParams{}, err
	}
	releaseID, releaseAt := o.StockReleasePending()
	cr := cancelRequestToPg(o)
	ask := o.StockReleaseAsk()
	var askPriorState *string
	var askAt *time.Time
	if releaseID != "" {
		s := ask.PriorState.String()
		askPriorState, askAt = &s, &ask.ReopenedAt
	}
	shortfalls, gap, err := stockDocs(o)
	if err != nil {
		return db.UpdateOrderParams{}, err
	}
	items, err := marshalLineItems(o.ConfirmedItems())
	if err != nil {
		return db.UpdateOrderParams{}, err
	}
	reducedBy, reductionReason, reducedAt := o.Reduction()
	return db.UpdateOrderParams{
		ConfirmedItems:                     items,
		SubtotalPaise:                      o.SubtotalPaise(),
		TaxPaise:                           o.TaxPaise(),
		GrandTotalPaise:                    o.GrandTotalPaise(),
		CgstPaise:                          o.Totals().Tax.CGST,
		SgstPaise:                          o.Totals().Tax.SGST,
		IgstPaise:                          o.Totals().Tax.IGST,
		RoundOffPaise:                      o.Totals().RoundOffPaise,
		ReducedByMembershipID:              pgUUIDFromStringOrNull(reducedBy.String()),
		ReductionReason:                    pgconv.ZeroToNil(reductionReason),
		ReducedAt:                          pgconv.PgTimestampPtr(reducedAt),
		StockReleaseReason:                 pgconv.ZeroToNil(ask.Reason),
		ID:                                 pgconv.PgUUID(oid),
		State:                              o.State().String(),
		InvoiceID:                          pgUUIDFromStringOrNull(o.InvoiceID()),
		ConsignmentNoteID:                  pgUUIDFromStringOrNull(o.ConsignmentNoteID()),
		ConfirmedAt:                        pgconv.PgTimestampPtr(o.ConfirmedAt()),
		PackedAt:                           pgconv.PgTimestampPtr(o.PackedAt()),
		InvoicedAt:                         pgconv.PgTimestampPtr(o.InvoicedAt()),
		DispatchedAt:                       pgconv.PgTimestampPtr(o.DispatchedAt()),
		DeliveredAt:                        pgconv.PgTimestampPtr(o.DeliveredAt()),
		CompletedAt:                        pgconv.PgTimestampPtr(o.CompletedAt()),
		DeliveryCorrectedAt:                pgconv.PgTimestampPtr(o.DeliveryCorrectedAt()),
		CancelledAt:                        pgconv.PgTimestampPtr(o.CancelledAt()),
		CancellationReason:                 o.CancellationReason(),
		CreditTermsDays:                    termsToPg(o.CreditTermsDays()),
		CreditOverrideByMembershipID:       overrideByToPg(o),
		CreditOverrideReason:               overrideReasonToPg(o),
		CreditOverrideAt:                   pgconv.PgTimestampPtr(overrideAt(o)),
		TokenReceiptID:                     receipt,
		TokenPaymentID:                     payment,
		ReservationRequestID:               pgUUIDFromStringOrNull(o.ReservationRequestID()),
		StockReleaseRequestID:              pgUUIDFromStringOrNull(releaseID),
		StockReleaseRequestedAt:            pgconv.PgTimestampPtr(releaseAt),
		CancelMoney:                        cancelMoneyToPg(o.CancelMoney()),
		CancelPriorState:                   cr.priorState,
		CancelRefundMethod:                 cr.refundMethod,
		CancelRefundReference:              cr.refundReference,
		CancelRefundOn:                     cr.refundOn,
		CancelledByMembershipID:            cr.by,
		CancelledByOperatorPersonID:        cr.operator,
		CancelRequestedAt:                  cr.requestedAt,
		StockReleasePriorState:             askPriorState,
		StockReleaseReservationRequestID:   pgUUIDFromStringOrNull(ask.ReservationRequestID),
		StockReleaseReopenedAt:             pgconv.PgTimestampPtr(askAt),
		StockReleaseReopenedByMembershipID: pgUUIDFromStringOrNull(ask.By.String()),
		AdvanceRequiredPaise:               o.AdvanceRequiredPaise(),
		AdvanceWaived:                      o.AdvanceWaived(),
		StockState:                         string(o.StockState()),
		StockRequestedAt:                   pgconv.PgTimestampPtr(o.StockRequestedAt()),
		StockRequestedByMembershipID:       pgUUIDFromStringOrNull(o.StockRequestedBy().String()),
		StockShortfalls:                    shortfalls,
		StockGap:                           gap,
	}, nil
}

// tokenRefToPg is the order's token ref as its two columns (receipt, payment): the one of the ref's kind is set, both
// are NULL when there is none.
func tokenRefToPg(o *order.Order) (receipt, payment pgtype.UUID, err error) {
	ref, ok := o.TokenRef()
	if !ok {
		return pgtype.UUID{}, pgtype.UUID{}, nil
	}
	id, err := uuid.Parse(ref.ID)
	if err != nil {
		return pgtype.UUID{}, pgtype.UUID{}, fmt.Errorf("orders repo: parse token ref %q: %w", ref.ID, err)
	}
	if ref.Kind == order.TokenReceipt {
		return pgconv.PgUUID(id), pgtype.UUID{}, nil
	}
	return pgtype.UUID{}, pgconv.PgUUID(id), nil
}

// tokenRefFromPg is the token ref the two columns name (at most one is set, a CHECK), zero when neither is.
func tokenRefFromPg(receipt, payment pgtype.UUID) order.TokenRef {
	switch {
	case receipt.Valid:
		return order.TokenRef{Kind: order.TokenReceipt, ID: stringFromPgUUID(receipt)}
	case payment.Valid:
		return order.TokenRef{Kind: order.TokenChequePayment, ID: stringFromPgUUID(payment)}
	}
	return order.TokenRef{}
}

func termsFromPg(p *int32) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

func strFromPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func termsToPg(p *int) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p) //nolint:gosec // 0..365, checked by the aggregate and the column
	return &v
}

func overrideAt(o *order.Order) *time.Time {
	_, _, at := o.CreditOverride()
	return at
}

func overrideByToPg(o *order.Order) pgtype.UUID {
	by, _, _ := o.CreditOverride()
	return pgUUIDFromStringOrNull(by.String())
}

func overrideReasonToPg(o *order.Order) *string {
	_, reason, _ := o.CreditOverride()
	if reason == "" {
		return nil
	}
	return &reason
}

func orderRowToAggregate(row db.OrdersOrder) (*order.Order, error) {
	items, err := unmarshalLineItems(row.ConfirmedItems)
	if err != nil {
		return nil, err
	}
	basis, totals := salesTax(quotation.TaxBasis{CompanyState: row.CompanyStateCode, PlaceOfSupply: row.PlaceOfSupply, RoundOff: row.RoundOffRule}, row.SubtotalPaise,
		row.CgstPaise, row.SgstPaise, row.IgstPaise, row.RoundOffPaise, row.GrandTotalPaise)
	shortfalls, gap, err := stockFromDocs(row.StockShortfalls, row.StockGap)
	if err != nil {
		return nil, err
	}
	return order.UnmarshalFromDB(order.Snapshot{
		TaxBasis:              basis,
		Totals:                totals,
		ID:                    order.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:              tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		ApprovedQuotationID:   quotation.ID(pgconv.UUIDFromPg(row.ApprovedQuotationID).String()),
		CustomerLeadID:        quotation.CustomerLeadID(pgconv.UUIDFromPg(row.CustomerLeadID).String()),
		State:                 order.State(row.State),
		ConfirmedItems:        items,
		InvoiceID:             stringFromPgUUID(row.InvoiceID),
		ConsignmentNoteID:     stringFromPgUUID(row.ConsignmentNoteID),
		ConfirmedAt:           pgconv.TimePtrFromPg(row.ConfirmedAt),
		PackedAt:              pgconv.TimePtrFromPg(row.PackedAt),
		InvoicedAt:            pgconv.TimePtrFromPg(row.InvoicedAt),
		DispatchedAt:          pgconv.TimePtrFromPg(row.DispatchedAt),
		DeliveredAt:           pgconv.TimePtrFromPg(row.DeliveredAt),
		CompletedAt:           pgconv.TimePtrFromPg(row.CompletedAt),
		DeliveryCorrectedAt:   pgconv.TimePtrFromPg(row.DeliveryCorrectedAt),
		CancelledAt:           pgconv.TimePtrFromPg(row.CancelledAt),
		CancellationReason:    row.CancellationReason,
		Version:               row.Version,
		CreatedAt:             pgconv.TimeFromPg(row.CreatedAt),
		CreatedByMembershipID: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		SellerMembershipID:    memberid.ID(pgconv.UUIDFromPg(row.SellerMembershipID).String()),
		NumberSeq:             row.NumberSeq,
		CreditTermsDays:       termsFromPg(row.CreditTermsDays),
		CreditOverrideBy:      memberid.ID(stringFromPgUUID(row.CreditOverrideByMembershipID)),
		CreditOverrideReason:  strFromPtr(row.CreditOverrideReason),
		CreditOverrideAt:      pgconv.TimePtrFromPg(row.CreditOverrideAt),
		TokenRef:              tokenRefFromPg(row.TokenReceiptID, row.TokenPaymentID),
		AdvanceRequiredPaise:  row.AdvanceRequiredPaise,
		AdvanceWaived:         row.AdvanceWaived,
		StockState:            order.StockState(row.StockState),
		StockRequestedAt:      pgconv.TimePtrFromPg(row.StockRequestedAt),
		StockRequestedBy:      memberid.ID(stringFromPgUUID(row.StockRequestedByMembershipID)),
		StockShortfalls:       shortfalls,
		StockGap:              gap,
		BackorderOf:           order.ID(stringFromPgUUID(row.BackorderOfOrderID)),
		ReducedBy:             memberid.ID(stringFromPgUUID(row.ReducedByMembershipID)),
		ReductionReason:       strFromPtr(row.ReductionReason),
		ReducedAt:             pgconv.TimePtrFromPg(row.ReducedAt),

		ReservationRequestID:    stringFromPgUUID(row.ReservationRequestID),
		StockReleaseRequestID:   stringFromPgUUID(row.StockReleaseRequestID),
		StockReleaseRequestedAt: pgconv.TimePtrFromPg(row.StockReleaseRequestedAt),
		StockReleaseAsk:         stockReleaseAskFromPg(row),
		CancelMoney:             order.MoneyChoice(strFromPtr(row.CancelMoney)),
		CancelRequest:           cancelRequestFromPg(row),
	}), nil
}

func drainOrderEvents(ctx context.Context, tx pgx.Tx, o *order.Order) error {
	evs := o.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(o.TenantID().String())
	if err != nil {
		return fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, tid, asAny)
}

// cancelMoneyToPg is the cancel's money choice as its column: NULL for none.
func cancelMoneyToPg(m order.MoneyChoice) *string {
	if m == "" {
		return nil
	}
	s := string(m)
	return &s
}

// cancelRequestColumns is the cancel's request as the columns it is kept in: all NULL for an order not cancelled, and no
// refund columns for a cancel that does not refund.
type cancelRequestColumns struct {
	priorState, refundMethod, refundReference *string
	refundOn                                  pgtype.Date
	by, operator                              pgtype.UUID
	requestedAt                               pgtype.Timestamptz
}

func cancelRequestToPg(o *order.Order) cancelRequestColumns {
	req, ok := o.CancelRequest()
	if !ok {
		return cancelRequestColumns{}
	}
	prior := string(req.PriorState)
	c := cancelRequestColumns{priorState: &prior, by: pgUUIDFromStringOrNull(req.By.String()),
		operator: pgUUIDFromStringOrNull(req.OperatorPersonID), requestedAt: pgconv.PgTimestampPtr(&req.RequestedAt)}
	if r := req.Refund; r != nil {
		method := r.Method
		c.refundMethod, c.refundOn = &method, pgconv.PgDate(r.RefundedOn)
		if r.Reference != "" {
			ref := r.Reference
			c.refundReference = &ref
		}
	}
	return c
}

// cancelRequestFromPg rebuilds the cancel's request; zero when the order is not cancelled.
func cancelRequestFromPg(row db.OrdersOrder) order.CancelRequest {
	if row.CancelPriorState == nil {
		return order.CancelRequest{}
	}
	req := order.CancelRequest{PriorState: order.State(*row.CancelPriorState), By: memberid.ID(stringFromPgUUID(row.CancelledByMembershipID)),
		OperatorPersonID: stringFromPgUUID(row.CancelledByOperatorPersonID)}
	if t := pgconv.TimePtrFromPg(row.CancelRequestedAt); t != nil {
		req.RequestedAt = *t
	}
	if row.CancelRefundMethod != nil {
		req.Refund = &order.RefundInstruction{Method: *row.CancelRefundMethod, Reference: strFromPtr(row.CancelRefundReference),
			RefundedOn: pgconv.TimeFromPgDate(row.CancelRefundOn)}
	}
	return req
}

// stockReleaseAskFromPg is what the first ask of a waiting stock release said (zero when none waits).
func stockReleaseAskFromPg(row db.OrdersOrder) order.StockReleaseAsk {
	if row.StockReleasePriorState == nil {
		return order.StockReleaseAsk{}
	}
	return order.StockReleaseAsk{
		PriorState:           order.State(*row.StockReleasePriorState),
		ReservationRequestID: stringFromPgUUID(row.StockReleaseReservationRequestID),
		ReopenedAt:           pgconv.TimeFromPg(row.StockReleaseReopenedAt),
		By:                   memberid.ID(stringFromPgUUID(row.StockReleaseReopenedByMembershipID)),
		Reason:               strFromPtr(row.StockReleaseReason),
	}
}
