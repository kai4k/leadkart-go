// home_facts_pg.go — the Orders side of the Home summary (web contract A-1): what this
// module states about its own orders, as [homefacts.OrdersFacts]. Every read is bounded
// statements in one tenant transaction (RLS binds as well as the tenant_id predicate); the
// lead restriction is the caller's scope, decided by the Home.

package adapters

import (
	"context"
	"fmt"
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
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// HomeFacts is the pgx/sqlc-backed [homefacts.OrdersFacts].
type HomeFacts struct {
	tx       *pg.Transactor
	q        *db.Queries
	policies *PolicyReplicaRepository
}

var _ homefacts.OrdersFacts = (*HomeFacts)(nil)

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
	var zero T
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return zero, fmt.Errorf("orders home: parse tenant id: %w", err)
	}
	leads, err := listLeadIDs(r.LeadIDs)
	if err != nil {
		return zero, err
	}
	s := scoped{tenant: pgconv.PgUUID(tid), r: r, leads: leads}
	var out T
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		v, rerr := fn(ctx, h.q.WithTx(tx), s)
		out = v
		return rerr
	})
	return out, err
}

func id(u pgtype.UUID) string { return uuid.UUID(u.Bytes).String() }

// Policy satisfies [homefacts.OrdersFacts]: the company's business-day offset and default
// credit terms, from the replica of its commerce policy (the defaults when none is stored).
func (h *HomeFacts) Policy(ctx context.Context, tenantID tenancy.ID) (homefacts.BusinessPolicy, error) {
	v, err := h.policies.ReadPolicy(ctx, tenant.ID(string(tenantID)))
	if err != nil {
		return homefacts.BusinessPolicy{}, fmt.Errorf("orders home: policy: %w", err)
	}
	return homefacts.BusinessPolicy{
		OffsetMinutes: v.Policy.Expiry.BusinessDayUTCOffsetMinutes, CreditTermsDays: v.Policy.Credit.DefaultTermsDays,
	}, nil
}

// StateCounts satisfies [homefacts.OrdersFacts].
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

// Queues satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) Queues(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, cutoff time.Time, states []string, perState int) (map[string]homefacts.WaitingOrders, error) {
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

// Recent satisfies [homefacts.OrdersFacts].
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

// Receivables satisfies [homefacts.OrdersFacts]: one aggregate and one short oldest-first
// list, both over the rows of the receivables projection that are still owed.
func (h *HomeFacts) Receivables(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, asOf time.Time, termsDays, rows int) (homefacts.Receivables, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) (homefacts.Receivables, error) {
		ago := func(days int) pgtype.Timestamptz { return pgconv.PgRequiredTimestamp(asOf.AddDate(0, 0, -days)) }
		dueCutoff := ago(termsDays)
		t, err := q.HomeReceivablesTotals(ctx, db.HomeReceivablesTotalsParams{
			DueCutoff: dueCutoff, Cut16: ago(16), Cut31: ago(31), Cut61: ago(61),
			TenantID: s.tenant, RestrictLeads: s.r.Restricted, LeadIds: s.leads,
		})
		if err != nil {
			return homefacts.Receivables{}, fmt.Errorf("orders home: receivables: %w", err)
		}
		out := homefacts.Receivables{
			ToCollectPaise: t.ToCollect, OverduePaise: t.Overdue,
			Buckets:      homefacts.ReceivableBuckets{D0to15: t.Age015, D16to30: t.Age1630, D31to60: t.Age3160, Over60: t.AgeOver60},
			OpenInvoices: t.OpenInvoices, OverdueInvoices: t.OverdueInvoices, OverdueCustomers: t.OverdueCustomers, CustomersOver30: t.CustomersOver30,
		}
		if rows == 0 || t.Overdue == 0 {
			return out, nil
		}
		list, err := q.HomeOverdueReceivables(ctx, db.HomeOverdueReceivablesParams{
			TenantID: s.tenant, DueCutoff: dueCutoff, RestrictLeads: s.r.Restricted, LeadIds: s.leads,
			//nolint:gosec // rows is a small constant chosen by the Home (at most a handful)
			RowLimit: int32(rows),
		})
		if err != nil {
			return homefacts.Receivables{}, fmt.Errorf("orders home: overdue receivables: %w", err)
		}
		for _, row := range list {
			out.Oldest = append(out.Oldest, homefacts.ReceivableRow{
				InvoiceID: id(row.InvoiceID), InvoiceNumber: row.InvoiceNumber, CustomerLeadID: id(row.CustomerLeadID),
				IssuedAt: row.IssuedAt.Time, OutstandingPaise: row.OutstandingPaise,
			})
		}
		return out, nil
	})
}

// CollectedByDay satisfies [homefacts.OrdersFacts]: the days with payments, oldest first
// (the Home fills the quiet days in). The business day is the one conversion of the module
// (expiry.BusinessDay / expiry.DayStart, the orders list's placed days use it too): the
// statement counts whole days from the first instant of the business day `from` falls in.
func (h *HomeFacts) CollectedByDay(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time, offsetMinutes int) ([]homefacts.DayAmount, error) {
	first := expiry.BusinessDay(from, offsetMinutes)
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.DayAmount, error) {
		rows, err := q.HomeCollectedByDay(ctx, db.HomeCollectedByDayParams{
			DayZero:  pgconv.PgRequiredTimestamp(expiry.DayStart(first, offsetMinutes)),
			TenantID: s.tenant, ReceivedFrom: pgconv.PgRequiredTimestamp(from), ReceivedTo: pgconv.PgRequiredTimestamp(to),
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

// RecentPayments satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) RecentPayments(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, limit int) ([]homefacts.PaymentRow, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.PaymentRow, error) {
		//nolint:gosec // limit is a small constant chosen by the Home
		rowLimit := int32(limit)
		var out []homefacts.PaymentRow
		if s.r.Restricted {
			rows, err := q.HomeRecentPaymentsOfLeads(ctx, db.HomeRecentPaymentsOfLeadsParams{TenantID: s.tenant, LeadIds: s.leads, RowLimit: rowLimit})
			if err != nil {
				return nil, fmt.Errorf("orders home: recent payments of leads: %w", err)
			}
			for _, row := range rows {
				out = append(out, homefacts.PaymentRow{ID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), AmountPaise: row.AmountPaise, At: row.ReceivedAt.Time})
			}
			return out, nil
		}
		rows, err := q.HomeRecentPayments(ctx, db.HomeRecentPaymentsParams{TenantID: s.tenant, RowLimit: rowLimit})
		if err != nil {
			return nil, fmt.Errorf("orders home: recent payments: %w", err)
		}
		for _, row := range rows {
			out = append(out, homefacts.PaymentRow{ID: id(row.ID), CustomerLeadID: id(row.CustomerLeadID), AmountPaise: row.AmountPaise, At: row.ReceivedAt.Time})
		}
		return out, nil
	})
}

// TopProducts satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) TopProducts(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time, limit int) ([]homefacts.ProductSale, error) {
	billed, err := h.billed(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.ProductSale, error) {
		if billed {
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

// Customers satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) Customers(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, orderIDs []string) (map[string]homefacts.OrderRow, error) {
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) (map[string]homefacts.OrderRow, error) {
		ids, err := listLeadIDs(orderIDs) // a list of uuids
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

// SalesBySeller satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) SalesBySeller(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time, limit int) ([]homefacts.SellerSale, error) {
	billed, err := h.billed(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.SellerSale, error) {
		out := make([]homefacts.SellerSale, 0, limit)
		if billed {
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

// billed reports whether the company measures sales as billed (the default) rather than
// booked: its commerce policy's targets.basis, read from the replica.
func (h *HomeFacts) billed(ctx context.Context, tenantID tenancy.ID) (bool, error) {
	v, err := h.policies.ReadPolicy(ctx, tenant.ID(string(tenantID)))
	if err != nil {
		return false, fmt.Errorf("orders home: policy: %w", err)
	}
	return v.Policy.Targets.Basis != commercepolicy.TargetsBooked, nil
}

// Goals satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) Goals(ctx context.Context, tenantID tenancy.ID, period string, m homefacts.MemberRestriction) (map[string]int64, error) {
	members, err := listLeadIDs(m.Members) // a list of uuids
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

// MemberSales satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) MemberSales(ctx context.Context, tenantID tenancy.ID, m homefacts.MemberRestriction, from, to time.Time) (map[string]int64, error) {
	billed, err := h.billed(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	members, err := listLeadIDs(m.Members)
	if err != nil {
		return nil, err
	}
	return read(ctx, h, tenantID, homefacts.LeadRestriction{}, func(ctx context.Context, q *db.Queries, s scoped) (map[string]int64, error) {
		out := map[string]int64{}
		if billed {
			rows, err := q.BilledByMember(ctx, db.BilledByMemberParams{
				TenantID: s.tenant, FromAt: pgconv.PgRequiredTimestamp(from), ToAt: pgconv.PgRequiredTimestamp(to), RestrictMembers: !m.All, MemberIds: members,
			})
			if err != nil {
				return nil, fmt.Errorf("orders home: member sales: %w", err)
			}
			for _, row := range rows {
				out[id(row.SellerMembershipID)] = row.Paise
			}
			return out, nil
		}
		rows, err := q.BookedByMember(ctx, db.BookedByMemberParams{
			TenantID: s.tenant, FromAt: pgconv.PgRequiredTimestamp(from), ToAt: pgconv.PgRequiredTimestamp(to), RestrictMembers: !m.All, MemberIds: members,
		})
		if err != nil {
			return nil, fmt.Errorf("orders home: member sales: %w", err)
		}
		for _, row := range rows {
			out[id(row.SellerMembershipID)] = row.Paise
		}
		return out, nil
	})
}

// SalesByDay satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) SalesByDay(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time) ([]homefacts.DayIndexAmount, error) {
	billed, err := h.billed(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return read(ctx, h, tenantID, r, func(ctx context.Context, q *db.Queries, s scoped) ([]homefacts.DayIndexAmount, error) {
		f, t := pgconv.PgRequiredTimestamp(from), pgconv.PgRequiredTimestamp(to)
		var out []homefacts.DayIndexAmount
		if billed {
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
