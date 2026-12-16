// home_facts_pg.go — the Orders side of the Home summary (web contract A-1): what this
// module states about its own orders, as the Home's OrdersFacts port. Every read is bounded
// statements in one tenant transaction (RLS binds as well as the tenant_id predicate); the
// lead restriction is the caller's scope, decided by the Home.

package adapters

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// HomeFacts is the pgx/sqlc-backed answer to the Home's OrdersFacts port.
type HomeFacts struct {
	tx       *pg.Transactor
	q        *db.Queries
	policies *PolicyReplicaRepository
}

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool), policies: NewPolicyReplicaRepository(pool, tx)}
}

// scoped is one read's tenant and lead restriction, already in the shape sqlc binds.
type scoped struct {
	tenant pgtype.UUID
	r      homefacts.LeadRestriction
	leads  []pgtype.UUID
}

// read runs one bounded read in a tenant transaction. The lead array is never nil: a nil
// array binds as NULL, and `= ANY(NULL)` would match nothing by accident, not by rule.
func read[T any](ctx context.Context, h *HomeFacts, tenantID tenancy.ID, r homefacts.LeadRestriction, fn func(ctx context.Context, q *db.Queries, s scoped) (T, error)) (T, error) {
	return readPlanned(ctx, h, tenantID, r, false, fn)
}

// readPlanned is [read], planned per call when custom is set ([pg.Transactor.JoinTxPgxTenantCustomPlans]): for a
// statement whose catch-all arm (the lead restriction) a generic plan cannot fold, which then prices the company at a
// row and may read the wrong index.
func readPlanned[T any](ctx context.Context, h *HomeFacts, tenantID tenancy.ID, r homefacts.LeadRestriction, custom bool,
	fn func(ctx context.Context, q *db.Queries, s scoped) (T, error),
) (T, error) {
	var zero T
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return zero, fmt.Errorf("orders home: parse tenant id: %w", err)
	}
	leads, err := pgconv.ParseUUIDs("orders home: lead id", r.LeadIDs)
	if err != nil {
		return zero, err
	}
	s := scoped{tenant: pgconv.PgUUID(tid), r: r, leads: leads}
	var out T
	run := func(ctx context.Context, tx pgx.Tx) error {
		v, rerr := fn(ctx, h.q.WithTx(tx), s)
		out = v
		return rerr
	}
	if custom {
		err = h.tx.JoinTxPgxTenantCustomPlans(ctx, string(tenantID), run)
	} else {
		err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), run)
	}
	return out, err
}

func id(u pgtype.UUID) string { return uuid.UUID(u.Bytes).String() }

// Policy satisfies the Home's OrdersFacts port: the company's business-day offset and default
// credit terms, from the replica of its commerce policy (the defaults when none is stored).
func (h *HomeFacts) Policy(ctx context.Context, tenantID tenancy.ID) (homefacts.BusinessPolicy, error) {
	v, err := h.policies.ReadPolicy(ctx, tenant.ID(string(tenantID)))
	if err != nil {
		return homefacts.BusinessPolicy{}, fmt.Errorf("orders home: policy: %w", err)
	}
	return homefacts.BusinessPolicy{
		OffsetMinutes: v.Policy.Expiry.BusinessDayUTCOffsetMinutes, CreditTermsDays: v.Policy.Credit.DefaultTermsDays,
		Basis: v.Policy.Targets.Basis,
	}, nil
}

// StateCounts satisfies the Home's OrdersFacts port.
func (h *HomeFacts) StateCounts(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time) ([]homefacts.StateCount, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.StateCount, error) {
		rows, err := q.HomeOrderStateCounts(ctx, db.HomeOrderStateCountsParams{
			TenantID: s.tenant, PlacedFrom: pgconv.PgRequiredTimestamp(from), PlacedTo: pgconv.PgRequiredTimestamp(to),
			RestrictLeads: s.r.Restricted, LeadIds: s.leads,
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: state counts: %w", err)
		}
		out := make([]homefacts.StateCount, 0, len(rows))
		for _, row := range rows {
			out = append(out, homefacts.StateCount{State: row.State, Count: row.Orders})
		}
		return out, nil
	})
}

// pipelineQueueStates are the order states HomeQueues reads: its literal, the predicate of
// idx_orders_orders_tenant_pipeline. Another state would answer an empty queue, so Queues refuses it.
var pipelineQueueStates = []order.State{
	order.StateConfirmed, order.StatePacked, order.StateInvoiced, order.StateDispatching, order.StateDispatched,
}

// Queues satisfies the Home's OrdersFacts port. A state outside the pipeline is refused before
// the statement runs: HomeQueues would answer it empty, as if no order waited there.
func (h *HomeFacts) Queues(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, cutoff time.Time, states []string, perState int) (map[string]homefacts.WaitingOrders, error) {
	for _, s := range states {
		if !slices.Contains(pipelineQueueStates, order.State(s)) {
			return nil, fmt.Errorf("orders home: queues: %q is not a pipeline state (%v)", s, pipelineQueueStates)
		}
	}
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) (map[string]homefacts.WaitingOrders, error) {
		rows, err := q.HomeQueues(ctx, db.HomeQueuesParams{
			Cutoff: pgconv.PgRequiredTimestamp(cutoff), TenantID: s.tenant, States: states,
			RestrictLeads: s.r.Restricted, LeadIds: s.leads,
			//nolint:gosec // perState is a small constant chosen by the Home (a handful of rows)
			PerState: int32(perState),
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: queues: %w", err)
		}
		out := map[string]homefacts.WaitingOrders{}
		for _, row := range rows {
			w := out[row.State]
			w.Total, w.OverCutoff = row.Total, row.OverCutoff // the same on every row of a state
			w.Oldest = append(w.Oldest, homefacts.OrderRow{
				ID: id(row.ID), Number: documentnumber.Format(documentnumber.KindSalesOrder, row.NumberSeq),
				CustomerLeadID: id(row.CustomerLeadID), State: row.State,
				TotalPaise: row.GrandTotalPaise, Items: row.ItemCount, At: row.At.Time,
			})
			out[row.State] = w
		}
		return out, nil
	})
}

// Recent satisfies the Home's OrdersFacts port.
func (h *HomeFacts) Recent(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, limit int) ([]homefacts.OrderRow, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.OrderRow, error) {
		//nolint:gosec // limit is a small constant chosen by the Home (at most a handful of rows)
		rowLimit := int32(limit)
		var rows []db.HomeRecentOrdersRow
		var err error
		switch {
		case !s.r.Restricted:
			rows, err = q.HomeRecentOrders(ctx, db.HomeRecentOrdersParams{TenantID: s.tenant, RowLimit: rowLimit})
		case len(s.leads) > 0:
			// A restricted scope reads its own leads' orders (review RG1-I3).
			var mine []db.HomeRecentOrdersOfLeadsRow
			mine, err = q.HomeRecentOrdersOfLeads(ctx, db.HomeRecentOrdersOfLeadsParams{TenantID: s.tenant, LeadIds: s.leads, RowLimit: rowLimit})
			for _, row := range mine {
				rows = append(rows, db.HomeRecentOrdersRow(row))
			}
		}
		if err != nil {
			return nil, fmt.Errorf("orders home: recent: %w", err)
		}
		out := make([]homefacts.OrderRow, 0, len(rows))
		for _, row := range rows {
			out = append(out, homefacts.OrderRow{
				ID: id(row.ID), Number: documentnumber.Format(documentnumber.KindSalesOrder, row.NumberSeq),
				CustomerLeadID: id(row.CustomerLeadID), State: row.State,
				TotalPaise: row.GrandTotalPaise, Items: row.ItemCount, At: row.CreatedAt.Time,
			})
		}
		return out, nil
	})
}

// Receivables satisfies the Home's OrdersFacts port: one aggregate and one short oldest-first
// list, both over the rows of the receivables projection that are still owed.
func (h *HomeFacts) Receivables(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, today time.Time, rows int) (homefacts.Receivables, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) (homefacts.Receivables, error) {
		t, err := q.HomeReceivablesTotals(ctx, db.HomeReceivablesTotalsParams{
			Today:    pgconv.PgDate(today),
			TenantID: s.tenant, RestrictLeads: s.r.Restricted, LeadIds: s.leads,
		})
		if err != nil {
			return homefacts.Receivables{}, fmt.Errorf("orders home: receivables: %w", err)
		}
		out := homefacts.Receivables{
			ToCollectPaise: t.ToCollect, OverduePaise: t.Overdue,
			Buckets:      homefacts.ReceivableBuckets{NotDue: t.AgeNotDue, D1to30: t.Age130, D31to60: t.Age3160, D61to90: t.Age6190, Over90: t.AgeOver90},
			OpenInvoices: t.OpenInvoices, OverdueInvoices: t.OverdueInvoices, OverdueCustomers: t.OverdueCustomers, CustomersOver30: t.CustomersOver30,
		}
		if rows == 0 || t.Overdue == 0 {
			return out, nil
		}
		list, err := q.HomeOverdueReceivables(ctx, db.HomeOverdueReceivablesParams{
			TenantID: s.tenant, Today: pgconv.PgDate(today), RestrictLeads: s.r.Restricted, LeadIds: s.leads,
			//nolint:gosec // rows is a small constant chosen by the Home (at most a handful)
			RowLimit: int32(rows),
		})
		if err != nil {
			return homefacts.Receivables{}, fmt.Errorf("orders home: overdue receivables: %w", err)
		}
		for _, row := range list {
			rr := homefacts.ReceivableRow{
				InvoiceNumber: row.InvoiceNumber, CustomerLeadID: id(row.CustomerLeadID),
				DueOn: pgconv.TimeFromPgDate(row.DueOn), OutstandingPaise: row.OutstandingPaise,
			}
			if row.DocumentKind == query.DocumentOpening {
				rr.OpeningReceivableID = id(row.DocumentID)
			} else {
				rr.InvoiceID = id(row.DocumentID)
			}
			out.Oldest = append(out.Oldest, rr)
		}
		return out, nil
	})
}

// Cheques satisfies the Home's OrdersFacts port: the counters of the cheques widget in one pass over
// the cheques in play, then the first cheque to deposit (an in-hand index walk) and the first
// bounced cheque still waiting for its Section 138 demand notice. today is the business date.
func (h *HomeFacts) Cheques(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, today time.Time) (homefacts.Cheques, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) (homefacts.Cheques, error) {
		fresh := pgconv.PgDate(cheque.FreshFrom(today))
		t, err := q.HomeChequeTotals(ctx, db.HomeChequeTotalsParams{
			Today: pgconv.PgDate(today), WeekEnd: pgconv.PgDate(today.AddDate(0, 0, 7)), FreshFrom: fresh,
			TenantID: s.tenant, RestrictLeads: s.r.Restricted, LeadIds: s.leads,
		})
		if err != nil {
			return homefacts.Cheques{}, fmt.Errorf("orders home: cheque totals: %w", err)
		}
		out := homefacts.Cheques{
			ToDeposit:   homefacts.ChequeTotal{Count: t.ToDepositCount, Paise: t.ToDepositPaise},
			PostDated7d: homefacts.ChequeTotal{Count: t.PostDatedCount, Paise: t.PostDatedPaise},
			InClearing:  homefacts.ChequeTotal{Count: t.InClearingCount, Paise: t.InClearingPaise},
			BouncedOpen: homefacts.ChequeTotal{Count: t.BouncedCount, Paise: t.BouncedPaise},
		}
		if t.ToDepositCount > 0 {
			rows, err := q.HomeFirstChequeToDeposit(ctx, db.HomeFirstChequeToDepositParams{
				TenantID: s.tenant, FreshFrom: fresh, RestrictLeads: s.r.Restricted, LeadIds: s.leads,
			})
			if err != nil {
				return homefacts.Cheques{}, fmt.Errorf("orders home: first cheque to deposit: %w", err)
			}
			for _, row := range rows {
				date := pgconv.TimeFromPgDate(row.ChequeDate)
				if date.After(today) {
					continue // the earliest fresh cheque is post-dated: nothing to deposit
				}
				out.FirstToDeposit = &homefacts.ChequeRow{
					ID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), Number: row.ChequeNumber, DraweeBank: row.DraweeBank,
					ChequeDate: date, StaleOn: date.AddDate(0, 3, 0), AmountPaise: row.AmountPaise,
				}
			}
		}
		if t.BouncedCount > 0 {
			latest, err := q.HomeLatestOpenBounce(ctx, db.HomeLatestOpenBounceParams{TenantID: s.tenant, RestrictLeads: s.r.Restricted, LeadIds: s.leads})
			if err != nil {
				return homefacts.Cheques{}, fmt.Errorf("orders home: latest open bounce: %w", err)
			}
			for _, row := range latest {
				date := pgconv.TimeFromPgDate(row.ChequeDate)
				out.LatestBounced = &homefacts.ChequeRow{
					ID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), Number: row.ChequeNumber, DraweeBank: row.DraweeBank,
					ChequeDate: date, StaleOn: date.AddDate(0, 3, 0), AmountPaise: row.AmountPaise,
				}
			}
			rows, err := q.HomeChequeNoticesDue(ctx, db.HomeChequeNoticesDueParams{TenantID: s.tenant, Today: pgconv.PgDate(today), RestrictLeads: s.r.Restricted, LeadIds: s.leads})
			if err != nil {
				return homefacts.Cheques{}, fmt.Errorf("orders home: cheque notices due: %w", err)
			}
			for _, row := range rows {
				out.NoticesDue = row.Total
				out.FirstNoticeDue = &homefacts.NoticeRow{
					ChequeID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), Number: row.ChequeNumber,
					NoticeDueBy: pgconv.TimeFromPgDate(row.MemoReceivedOn).AddDate(0, 0, noticeWindowDays),
				}
			}
		}
		return out, nil
	})
}

// noticeWindowDays is how many days after the bank's return memo the Section 138 demand notice must go out.
const noticeWindowDays = 30

// CollectedByDay satisfies the Home's OrdersFacts port: the days with money received, oldest first
// (the Home fills the quiet days in). The business day is the one conversion of the module
// (expiry.BusinessDay / expiry.DayStart, the orders list's placed days use it too): the
// statement counts a payment's whole days from the first instant of the business day `from` falls in, and a
// receipt's from that day's date; receipts are read by their date over the business days [from, to) begins and
// ends on (the Home asks whole days). It plans per call: under a generic plan the company is priced at a row and the
// receipts arm may read idx_orders_receipts_customer_received over the company's whole history instead of the
// window's range of idx_orders_receipts_tenant_received (measured in the Home plan gate).
func (h *HomeFacts) CollectedByDay(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time, offsetMinutes int) ([]homefacts.DayAmount, error) {
	first := expiry.BusinessDay(from, offsetMinutes)
	return readPlanned(ctx, h, tenantID, r, true, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.DayAmount, error) {
		rows, err := q.HomeCollectedByDay(ctx, db.HomeCollectedByDayParams{
			DayZero:  pgconv.PgRequiredTimestamp(expiry.DayStart(first, offsetMinutes)),
			TenantID: s.tenant, ReceivedFrom: pgconv.PgRequiredTimestamp(from), ReceivedTo: pgconv.PgRequiredTimestamp(to),
			ReceivedOnFrom: pgconv.PgDate(first), ReceivedOnTo: pgconv.PgDate(expiry.BusinessDay(to, offsetMinutes)),
			RestrictLeads: s.r.Restricted, LeadIds: s.leads,
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: collected by day: %w", err)
		}
		out := make([]homefacts.DayAmount, 0, len(rows))
		for _, row := range rows {
			out = append(out, homefacts.DayAmount{Date: first.AddDate(0, 0, int(row.DayIndex)).Format(time.DateOnly), Paise: row.Paise})
		}
		return out, nil
	})
}

// recentPaymentsEpoch is the business day the recent payments' day index counts from: any fixed day works, the index
// only orders the rows and is turned back into the date.
var recentPaymentsEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// RecentPayments satisfies the Home's OrdersFacts port: the newest money received, receipts and payments in one order
// (the business day, then the instant, then the id; F28). A payment is at the instant it was received. A receipt is
// dated, not timed: it is at the instant it was recorded, or at the last second of its day when it was recorded after
// that day, so every row is within its business day and the list reads newest first.
func (h *HomeFacts) RecentPayments(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, limit, offsetMinutes int) ([]homefacts.PaymentRow, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.PaymentRow, error) {
		//nolint:gosec // limit is a small constant chosen by the Home
		rowLimit := int32(limit)
		dayZero, firstDay := pgconv.PgRequiredTimestamp(expiry.DayStart(recentPaymentsEpoch, offsetMinutes)), pgconv.PgDate(recentPaymentsEpoch)
		var rows []db.HomeRecentPaymentsRow
		if s.r.Restricted {
			mine, err := q.HomeRecentPaymentsOfLeads(ctx, db.HomeRecentPaymentsOfLeadsParams{
				LeadIds: s.leads, DayZero: dayZero, TenantID: s.tenant, RowLimit: rowLimit, FirstDay: firstDay,
			})
			if err != nil {
				return nil, fmt.Errorf("orders home: recent payments of leads: %w", err)
			}
			for _, row := range mine {
				rows = append(rows, db.HomeRecentPaymentsRow(row))
			}
		} else {
			var err error
			if rows, err = q.HomeRecentPayments(ctx, db.HomeRecentPaymentsParams{DayZero: dayZero, TenantID: s.tenant, RowLimit: rowLimit, FirstDay: firstDay}); err != nil {
				return nil, fmt.Errorf("orders home: recent payments: %w", err)
			}
		}
		out := make([]homefacts.PaymentRow, 0, len(rows))
		for _, row := range rows {
			dayEnd := expiry.DayStart(recentPaymentsEpoch.AddDate(0, 0, int(row.DayIndex)+1), offsetMinutes).Add(-time.Second)
			at := row.At.Time
			if at.After(dayEnd) {
				at = dayEnd
			}
			out = append(out, homefacts.PaymentRow{ID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), AmountPaise: row.AmountPaise, At: at})
		}
		return out, nil
	})
}

// TopProducts satisfies the Home's OrdersFacts port.
func (h *HomeFacts) TopProducts(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, basis string, from, to time.Time, limit int) ([]homefacts.ProductSale, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.ProductSale, error) {
		if billed(basis) {
			rows, err := q.HomeTopProductsBilled(ctx, db.HomeTopProductsBilledParams{
				TenantID: s.tenant, FromAt: pgconv.PgRequiredTimestamp(from), ToAt: pgconv.PgRequiredTimestamp(to),
				RestrictLeads: s.r.Restricted, LeadIds: s.leads,
				//nolint:gosec // limit is a small constant chosen by the Home
				RowLimit: int32(limit),
			})
			if err != nil {
				return nil, fmt.Errorf("orders home: top products: %w", err)
			}
			out := make([]homefacts.ProductSale, 0, len(rows))
			for _, row := range rows {
				out = append(out, homefacts.ProductSale{ProductID: row.ProductID, SoldPaise: row.SoldPaise})
			}
			return out, nil
		}
		rows, err := q.HomeTopProducts(ctx, db.HomeTopProductsParams{
			TenantID: s.tenant, PlacedFrom: pgconv.PgRequiredTimestamp(from), PlacedTo: pgconv.PgRequiredTimestamp(to),
			RestrictLeads: s.r.Restricted, LeadIds: s.leads,
			//nolint:gosec // limit is a small constant chosen by the Home
			RowLimit: int32(limit),
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: top products: %w", err)
		}
		out := make([]homefacts.ProductSale, 0, len(rows))
		for _, row := range rows {
			out = append(out, homefacts.ProductSale{ProductID: row.ProductID, SoldPaise: row.SoldPaise})
		}
		return out, nil
	})
}

// Customers satisfies the Home's OrdersFacts port.
func (h *HomeFacts) Customers(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, orderIDs []string) (map[string]homefacts.OrderRow, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) (map[string]homefacts.OrderRow, error) {
		ids, err := pgconv.ParseUUIDs("orders home: order id", orderIDs)
		if err != nil {
			return nil, err
		}
		rows, err := q.HomeOrderCustomers(ctx, db.HomeOrderCustomersParams{
			TenantID: s.tenant, OrderIds: ids, RestrictLeads: s.r.Restricted, LeadIds: s.leads,
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: customers: %w", err)
		}
		out := make(map[string]homefacts.OrderRow, len(rows))
		for _, row := range rows {
			out[id(row.ID)] = homefacts.OrderRow{
				ID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), State: row.State,
				TotalPaise: row.GrandTotalPaise, Items: row.ItemCount, At: row.CreatedAt.Time,
			}
		}
		return out, nil
	})
}

// SalesBySeller satisfies the Home's OrdersFacts port.
func (h *HomeFacts) SalesBySeller(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, basis string, from, to time.Time, limit int) ([]homefacts.SellerSale, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.SellerSale, error) {
		out := make([]homefacts.SellerSale, 0, limit)
		if billed(basis) {
			rows, err := q.HomeSalesBySellerBilled(ctx, db.HomeSalesBySellerBilledParams{
				TenantID: s.tenant, FromAt: pgconv.PgRequiredTimestamp(from), ToAt: pgconv.PgRequiredTimestamp(to),
				RestrictLeads: s.r.Restricted, LeadIds: s.leads,
				//nolint:gosec // limit is a small constant chosen by the Home
				RowLimit: int32(limit),
			})
			if err != nil {
				return nil, fmt.Errorf("orders home: sales by seller: %w", err)
			}
			for _, row := range rows {
				out = append(out, homefacts.SellerSale{MembershipID: id(row.SellerMembershipID), SoldPaise: row.SoldPaise})
			}
			return out, nil
		}
		rows, err := q.HomeSalesBySeller(ctx, db.HomeSalesBySellerParams{
			TenantID: s.tenant, PlacedFrom: pgconv.PgRequiredTimestamp(from), PlacedTo: pgconv.PgRequiredTimestamp(to),
			RestrictLeads: s.r.Restricted, LeadIds: s.leads,
			//nolint:gosec // limit is a small constant chosen by the Home
			RowLimit: int32(limit),
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: sales by seller: %w", err)
		}
		for _, row := range rows {
			out = append(out, homefacts.SellerSale{MembershipID: id(row.SellerMembershipID), SoldPaise: row.SoldPaise})
		}
		return out, nil
	})
}

// billed reports whether a sales basis measures billed (the default) rather than booked: the
// basis the Home read once from the company's policy ([HomeFacts.Policy]).
func billed(basis string) bool { return basis != commercepolicy.TargetsBooked }

// Goals satisfies the Home's OrdersFacts port.
func (h *HomeFacts) Goals(ctx context.Context, tenantID tenancy.ID, period string, m homefacts.MemberRestriction) (map[string]int64, error) {
	members, err := pgconv.ParseUUIDs("orders home: member id", m.Members)
	if err != nil {
		return nil, err
	}
	return read(ctx, h, tenantID, homefacts.LeadRestriction{}, func(ctx context.Context, q *db.Queries, s scoped) (map[string]int64, error) {
		rows, err := q.ListTargetPlans(ctx, db.ListTargetPlansParams{
			TenantID: s.tenant, PeriodFrom: period, PeriodTo: period, RestrictMembers: !m.All, MemberIds: members,
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: goals: %w", err)
		}
		out := make(map[string]int64, len(rows))
		for _, row := range rows {
			if row.ValuePaise != nil {
				out[id(row.MembershipID)] = *row.ValuePaise
			}
		}
		return out, nil
	})
}

// MemberSales satisfies the Home's OrdersFacts port.
func (h *HomeFacts) MemberSales(ctx context.Context, tenantID tenancy.ID, m homefacts.MemberRestriction, basis string, from, to time.Time) (map[string]int64, error) {
	members, err := pgconv.ParseUUIDs("orders home: member id", m.Members)
	if err != nil {
		return nil, err
	}
	return read(ctx, h, tenantID, homefacts.LeadRestriction{}, func(ctx context.Context, q *db.Queries, s scoped) (map[string]int64, error) {
		return achievedByMember(ctx, q, s.tenant, basis, !m.All, members, pgconv.PgRequiredTimestamp(from), pgconv.PgRequiredTimestamp(to))
	})
}

// SalesByDay satisfies the Home's OrdersFacts port.
func (h *HomeFacts) SalesByDay(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, basis string, from, to time.Time) ([]homefacts.DayIndexAmount, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.DayIndexAmount, error) {
		f, t := pgconv.PgRequiredTimestamp(from), pgconv.PgRequiredTimestamp(to)
		var out []homefacts.DayIndexAmount
		if billed(basis) {
			rows, err := q.HomeSalesByDayBilled(ctx, db.HomeSalesByDayBilledParams{TenantID: s.tenant, DayZero: f, FromAt: f, ToAt: t, RestrictLeads: s.r.Restricted, LeadIds: s.leads})
			if err != nil {
				return nil, fmt.Errorf("orders home: sales by day: %w", err)
			}
			for _, row := range rows {
				out = append(out, homefacts.DayIndexAmount{Day: int(row.DayIndex), Paise: row.Paise})
			}
			return out, nil
		}
		rows, err := q.HomeSalesByDayBooked(ctx, db.HomeSalesByDayBookedParams{TenantID: s.tenant, DayZero: f, FromAt: f, ToAt: t, RestrictLeads: s.r.Restricted, LeadIds: s.leads})
		if err != nil {
			return nil, fmt.Errorf("orders home: sales by day: %w", err)
		}
		for _, row := range rows {
			out = append(out, homefacts.DayIndexAmount{Day: int(row.DayIndex), Paise: row.Paise})
		}
		return out, nil
	})
}
