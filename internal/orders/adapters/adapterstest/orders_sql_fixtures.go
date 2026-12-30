// Package adapterstest wraps the shipped sqlc fixture queries (adapters/sql/*_fixtures.sql) the
// orders adapter integration tests seed and probe with, so no test writes SQL itself.
package adapterstest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// steps runs each step in order and stops at the first error.
func steps(ctx context.Context, fns ...func(context.Context) error) error {
	for i, fn := range fns {
		if err := fn(ctx); err != nil {
			return fmt.Errorf("fixture step %d: %w", i, err)
		}
	}
	return nil
}

func uid(what, s string) (pgtype.UUID, error) { return pgconv.ParseUUID(what, s) }

// ReplicaRole turns FK/trigger enforcement off for the session so bulk seeds skip them.
func ReplicaRole(ctx context.Context, x db.DBTX) error { return db.New(x).FixtureAReplicaRole(ctx) }

// SetLocalTimeZone sets the transaction-local time zone.
func SetLocalTimeZone(ctx context.Context, x db.DBTX, zone string) error {
	return db.New(x).FixtureASetLocalTimeZone(ctx, zone)
}

// SeedCredit loads the credit-read plan-gate corpus for seed.
func SeedCredit(ctx context.Context, x db.DBTX, seed string) error {
	q := db.New(x)
	f := func(fn func(context.Context, string) error) func(context.Context) error {
		return func(c context.Context) error { return fn(c, seed) }
	}
	return steps(ctx,
		f(func(c context.Context, s string) error { return q.FixtureACreditInvoices(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditOrders(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditInvoiceReceivables(c, s) }),
		f(func(c context.Context, s string) error { return q.FixtureACreditOpeningReceivables(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditOpeningReceivableReceivables(c, s) }),
		f(func(c context.Context, s string) error { return q.FixtureACreditApplications(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditApplicationReversals(c, s) }),
		f(func(c context.Context, s string) error { return q.FixtureACreditAdvanceRefunds(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditAdvanceRefundReversals(c, s) }),
		f(func(c context.Context, s string) error { return q.FixtureACreditPayments(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditCreditNotes(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditWriteOffs(c, s) }),
		f(func(c context.Context, s string) error { return q.FixtureACreditCheques(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditChequeAllocations(c, s) }), f(func(c context.Context, s string) error { return q.FixtureACreditChequeReturns(c, s) }),
	)
}

// SeedCustomerList loads the customer-list plan-gate corpus.
func SeedCustomerList(ctx context.Context, x db.DBTX) error {
	q := db.New(x)
	return steps(ctx, func(c context.Context) error { return q.FixtureACustomerListInvoiceReceivables(c) }, func(c context.Context) error { return q.FixtureACustomerListOpeningReceivables(c) },
		func(c context.Context) error { return q.FixtureACustomerListReceipts(c) }, func(c context.Context) error { return q.FixtureACustomerListAccounts(c) })
}

// SeedExposure loads the customer-exposure plan-gate corpus.
func SeedExposure(ctx context.Context, x db.DBTX) error {
	q := db.New(x)
	return steps(ctx, func(c context.Context) error { return q.FixtureAExposureInvoiceReceivables(c) }, func(c context.Context) error { return q.FixtureAExposureOpeningReceivables(c) },
		func(c context.Context) error { return q.FixtureAExposureOrders(c) }, func(c context.Context) error { return q.FixtureAExposureWindowOrders(c) }, func(c context.Context) error { return q.FixtureAExposureWindowReceivables(c) },
		func(c context.Context) error { return q.FixtureAExposurePayments(c) }, func(c context.Context) error { return q.FixtureAExposureReceipts(c) }, func(c context.Context) error { return q.FixtureAExposureHeldReceipts(c) })
}

// CreditToApplyBody is the shipped body of orders.customer_credit_to_apply_paise.
func CreditToApplyBody(ctx context.Context, x db.DBTX) (string, error) {
	return db.New(x).FixtureACreditToApplyBody(ctx)
}

// CustomerHistoryCount counts a customer's history rows.
func CustomerHistoryCount(ctx context.Context, x db.DBTX, tenantID tenancy.ID, leadID string) (int64, error) {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return 0, err
	}
	l, err := uid("lead", leadID)
	if err != nil {
		return 0, err
	}
	return db.New(x).FixtureACustomerHistoryCount(ctx, db.FixtureACustomerHistoryCountParams{TenantID: t, CustomerLeadID: l})
}

// CustomerHistoryImportCounts returns imported, by-operator and total history rows for a tenant.
func CustomerHistoryImportCounts(ctx context.Context, x db.DBTX, operatorID string, tenantID tenancy.ID) (imported, byOperator, total int64, err error) {
	o, err := uid("operator", operatorID)
	if err != nil {
		return 0, 0, 0, err
	}
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return 0, 0, 0, err
	}
	r, err := db.New(x).FixtureACustomerHistoryImportCounts(ctx, db.FixtureACustomerHistoryImportCountsParams{OperatorPersonID: o, TenantID: t})
	return r.Imported, r.ByOperator, r.Total, err
}

// SeedBatchAllocations loads the batch-allocation plan-gate corpus.
func SeedBatchAllocations(ctx context.Context, x db.DBTX, seed string) error {
	return db.New(x).FixtureABatchAllocationsSeed(ctx, seed)
}

// BatchAllocationRows lists an order's allocation row states.
func BatchAllocationRows(ctx context.Context, x db.DBTX, orderID string) ([]string, error) {
	o, err := uid("order", orderID)
	if err != nil {
		return nil, err
	}
	return db.New(x).FixtureABatchAllocationRows(ctx, o)
}

// DeleteBatchAllocations deletes an order's allocation rows.
func DeleteBatchAllocations(ctx context.Context, x db.DBTX, orderID string) error {
	o, err := uid("order", orderID)
	if err != nil {
		return err
	}
	return db.New(x).FixtureABatchAllocationDelete(ctx, o)
}

// DispatchRequestCount counts visible dispatch requests.
func DispatchRequestCount(ctx context.Context, x db.DBTX) (int64, error) {
	return db.New(x).FixtureADispatchRequestCount(ctx)
}

// TouchDispatchRequest updates a dispatch request and returns the rows hit.
func TouchDispatchRequest(ctx context.Context, x db.DBTX, id string) (int64, error) {
	u, err := uid("dispatch request", id)
	if err != nil {
		return 0, err
	}
	return db.New(x).FixtureADispatchRequestTouch(ctx, u)
}

// DeleteDispatchRequest deletes a dispatch request and returns the rows hit.
func DeleteDispatchRequest(ctx context.Context, x db.DBTX, id string) (int64, error) {
	u, err := uid("dispatch request", id)
	if err != nil {
		return 0, err
	}
	return db.New(x).FixtureADispatchRequestDelete(ctx, u)
}

// SeedDepositSlips loads the deposit-slip corpus; splitAccounts spreads the slips over 15 accounts.
func SeedDepositSlips(ctx context.Context, x db.DBTX, splitAccounts bool) error {
	q := db.New(x)
	return steps(ctx,
		func(c context.Context) error { return q.FixtureADepositSlipsSeed(c, splitAccounts) },
		func(c context.Context) error { return q.FixtureADepositSlipChequesSeed(c) })
}

// SeedHomeCheques loads the home-cheques corpus.
func SeedHomeCheques(ctx context.Context, x db.DBTX) error {
	q := db.New(x)
	return steps(ctx, func(c context.Context) error { return q.FixtureAHomeChequesCheques(c) }, func(c context.Context) error { return q.FixtureAHomeChequesReturns(c) })
}

// HomeChequeProbe is the cheque-register shape the home-cheques test reads back.
type HomeChequeProbe struct{ InHandDue, Deposited, Bounced int64 }

// AddStaleCheque adds an in-hand cheque older than the freshness window.
func AddStaleCheque(ctx context.Context, x db.DBTX, tenantID tenancy.ID) error {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return err
	}
	return db.New(x).FixtureAHomeStaleCheque(ctx, t)
}

// AddLapsedAndSettledBounces adds one lapsed and one settled bounced cheque.
func AddLapsedAndSettledBounces(ctx context.Context, x db.DBTX, tenantID tenancy.ID) error {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return err
	}
	return db.New(x).FixtureAHomeLapsedAndSettledBounces(ctx, t)
}

// HomeChequeCounts counts a tenant's cheques by register bucket.
func HomeChequeCounts(ctx context.Context, x db.DBTX, tenantID tenancy.ID, freshFrom time.Time) (HomeChequeProbe, error) {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return HomeChequeProbe{}, err
	}
	r, err := db.New(x).FixtureAHomeChequeCounts(ctx, db.FixtureAHomeChequeCountsParams{FreshFrom: pgconv.PgDate(freshFrom), TenantID: t})
	return HomeChequeProbe{r.InHandDue, r.Deposited, r.Bounced}, err
}

// LatestBouncedNumber is the newest bounced cheque's number.
func LatestBouncedNumber(ctx context.Context, x db.DBTX, tenantID tenancy.ID) (string, error) {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return "", err
	}
	return db.New(x).FixtureAHomeLatestBouncedNumber(ctx, t)
}

// SeedHomeCompany loads one company's realistic home-facts corpus (ordersPerCompany orders).
func SeedHomeCompany(ctx context.Context, x db.DBTX, tenantID tenancy.ID, ordersPerCompany int32) error {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return err
	}
	q := db.New(x)
	one := func(fn func(context.Context, pgtype.UUID) error) func(context.Context) error {
		return func(c context.Context) error { return fn(c, t) }
	}
	return steps(ctx,
		func(c context.Context) error {
			return q.FixtureAHomeOrders(c, db.FixtureAHomeOrdersParams{TenantID: t, OrdersPerCompany: ordersPerCompany})
		},
		one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeInvoices(c, t) }), one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeSalesLedger(c, t) }), one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomePayments(c, t) }),
		one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeReceipts(c, t) }), one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeInvoiceReceivables(c, t) }), one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeOpeningReceivables(c, t) }),
		one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeTargetPlans(c, t) }), one(func(c context.Context, t pgtype.UUID) error { return q.FixtureAHomeTargetPlanLines(c, t) }),
	)
}

// NewestOrderIDs lists a tenant's eight newest order ids.
func NewestOrderIDs(ctx context.Context, x db.DBTX, tenantID tenancy.ID) ([]string, error) {
	t, err := uid("tenant", tenantID.String())
	if err != nil {
		return nil, err
	}
	return db.New(x).FixtureAHomeNewestOrderIDs(ctx, t)
}
