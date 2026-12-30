package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// The capped row counts of the export accept (sql/orders_export_counts.sql): each binds its list's own params,
// and plans custom as the list does (catch-all arms).

// CountOrders satisfies [query.OrderReader].
func (r *OrderReader) CountOrders(ctx context.Context, tenantID tenancy.ID, f query.OrderListFilter, limit int) (int, error) {
	p, err := orderParams(tenantID, f, 0)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountOrdersCapped(ctx, db.CountOrdersCappedParams{
			TenantID: p.TenantID, State: p.State, States: p.States, CustomerLeadID: p.CustomerLeadID,
			RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, StockShort: p.StockShort,
			PlacedFrom: p.PlacedFrom, PlacedTo: p.PlacedTo, AmountMin: p.AmountMin, AmountMax: p.AmountMax,
			Invoiced: p.Invoiced, Dispatched: p.Dispatched, NumberSeq: p.NumberSeq,
			RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("orders list: count: %w", err)
	}
	return int(n), nil
}

// CountOpen satisfies [query.ReceivableReader].
func (s *ReceivableStore) CountOpen(ctx context.Context, tenantID tenancy.ID, f query.ReceivableFilter, limit int) (int, error) {
	f.Sort = query.ReceivableFilter{}.Sort // the due-date params carry every filter
	params, err := receivablesPageParams(tenantID, f, pagination.Cursor{}, 0)
	if err != nil {
		return 0, err
	}
	p, ok := params.(db.ListReceivablesPageParams)
	if !ok {
		return 0, fmt.Errorf("orders receivables: count params are %T", params)
	}
	var n int64
	err = s.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = s.q.WithTx(tx).CountReceivablesCapped(ctx, db.CountReceivablesCappedParams{
			TenantID: p.TenantID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CustomerLeadID: p.CustomerLeadID,
			DueFrom: p.DueFrom, DueTo: p.DueTo, MissingBillNumber: p.MissingBillNumber,
			IssuedFrom: p.IssuedFrom, IssuedTo: p.IssuedTo, OutstandingMin: p.OutstandingMin, OutstandingMax: p.OutstandingMax,
			ChequeInHand: p.ChequeInHand, NumberPrefix: p.NumberPrefix,
			RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("orders receivables: count: %w", err)
	}
	return int(n), nil
}

// CountAccounts satisfies [query.CustomerAccountLister].
func (r *CustomerAccountRepository) CountAccounts(ctx context.Context, tenantID tenancy.ID, f query.CustomerAccountFilter, limit int) (int, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("customer accounts: parse tenant id: %w", err)
	}
	leadIDs, err := pgconv.ParseUUIDs("customer accounts: scoped lead id", f.LeadIDs)
	if err != nil {
		return 0, err
	}
	params := db.CountCustomerAccountsCappedParams{
		TenantID: pgconv.PgUUID(tid), RestrictLeads: f.RestrictToLeads, LeadIds: leadIDs, OverdueBefore: pgconv.PgDate(f.OverdueBefore),
		RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
	}
	if f.Hold != "" {
		params.Hold = &f.Hold
	}
	if f.HasOverdue {
		params.HasOverdue = &f.HasOverdue
	}
	if f.OverLimit {
		params.OverLimit, params.DefaultLimitPaise = &f.OverLimit, &f.DefaultLimitPaise
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountCustomerAccountsCapped(ctx, params)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("customer accounts: count: %w", err)
	}
	return int(n), nil
}

// CountQuotations satisfies [query.QuotationReader].
func (r *QuotationReader) CountQuotations(ctx context.Context, tenantID tenancy.ID, f query.QuotationListFilter, limit int) (int, error) {
	f.Sort = query.QuotationListFilter{}.Sort // the placed-date params carry every filter
	params, err := quotationPageParams(tenantID, f, pagination.Cursor{}, 0)
	if err != nil {
		return 0, err
	}
	p, ok := params.(db.ListQuotationsPageParams)
	if !ok {
		return 0, fmt.Errorf("orders list: quotation count params are %T", params)
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountQuotationsCapped(ctx, db.CountQuotationsCappedParams{
			TenantID: p.TenantID, State: p.State, States: p.States, CustomerLeadID: p.CustomerLeadID,
			RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, PlacedFrom: p.PlacedFrom, PlacedTo: p.PlacedTo,
			AmountMin: p.AmountMin, AmountMax: p.AmountMax, NumberSeq: p.NumberSeq, NeedsApproval: p.NeedsApproval,
			RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("orders list: count quotations: %w", err)
	}
	return int(n), nil
}

// CountCheques satisfies [query.ChequeReader].
func (r *ChequeRepository) CountCheques(ctx context.Context, tenantID tenancy.ID, f query.ChequeFilter, limit int) (int, error) {
	f.Sort = query.ChequeFilter{}.Sort // the date-sorted params carry every filter
	params, err := chequePageParams(tenantID, f, pagination.Cursor{}, 0)
	if err != nil {
		return 0, err
	}
	p, ok := params.(db.ListChequesPageParams)
	if !ok {
		return 0, fmt.Errorf("orders cheques: count params are %T", params)
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountChequesCapped(ctx, db.CountChequesCappedParams{
			TenantID: p.TenantID, State: p.State, CustomerLeadID: p.CustomerLeadID, DueBy: p.DueBy, DatedAfter: p.DatedAfter,
			AmountMin: p.AmountMin, AmountMax: p.AmountMax, BankPrefix: p.BankPrefix, NumberPrefix: p.NumberPrefix,
			RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds,
			RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("orders cheques: count: %w", err)
	}
	return int(n), nil
}

// CountDepositSlips satisfies [query.DepositSlipReader].
func (r *DepositSlipRepository) CountDepositSlips(ctx context.Context, tenantID tenancy.ID, f query.DepositSlipFilter, limit int) (int, error) {
	params, err := depositSlipParams(tenantID, f, 0)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountDepositSlipsCapped(ctx, db.CountDepositSlipsCappedParams{
			TenantID: params.TenantID, BankAccountIds: params.BankAccountIds, States: params.States,
			CreatedFrom: params.CreatedFrom, CreatedTo: params.CreatedTo, NumberSeq: params.NumberSeq,
			RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("deposit slip repo: count: %w", err)
	}
	return int(n), nil
}

// CountReceipts satisfies [query.ReceiptListReader].
func (r *ReceiptReader) CountReceipts(ctx context.Context, tenantID tenancy.ID, f query.ReceiptFilter, limit int) (int, error) {
	a, err := receiptsListArgsOf(tenantID, f, listquery.Sort{}, pagination.Cursor{}, 0)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountReceiptsCapped(ctx, db.CountReceiptsCappedParams{
			TenantID: a.tenant, Statuses: a.statuses, Methods: a.methods, RestrictLeads: a.restrict, LeadIds: a.leads,
			CustomerLeadID: a.customer, OrderID: a.order, ReceivedFrom: a.from, ReceivedTo: a.to, Searching: a.searching,
			NumberPrefix: a.numberPrefix, ReferencePrefix: a.referencePrefix, SearchLeadIds: a.searchLeads,
			RowCap: int32(limit), //nolint:gosec // at most MaxExportRows+1
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("orders receipts: count: %w", err)
	}
	return int(n), nil
}
