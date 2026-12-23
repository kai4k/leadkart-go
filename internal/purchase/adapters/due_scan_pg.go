package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// DueScanRepository is the pgx/sqlc-backed [jobs.DueScanRepo]. The tenant list is a platform read; every
// other method runs under the tenant scope (TxScopeTenant semantics: WithinTxPgxTenant binds the RLS GUC
// from the explicit tenant id) of the company it scans.
type DueScanRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ jobs.DueScanRepo = (*DueScanRepository)(nil)

// NewDueScanRepository wires the repository.
func NewDueScanRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DueScanRepository {
	return &DueScanRepository{tx: tx, q: db.New(pool)}
}

// ListTenants lists the companies with an open order, an unpaid bill or an open challan (read as the platform).
func (r *DueScanRepository) ListTenants(ctx context.Context) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListTenantsWithOpenPurchaseWork(ctx)
		for _, t := range rows {
			out = append(out, uuid.UUID(t.Bytes))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("purchase due scan repo: tenants: %w", err)
	}
	return out, nil
}

// ListLateOrders lists the company's open orders past their expected date.
func (r *DueScanRepository) ListLateOrders(ctx context.Context, tenantID uuid.UUID, today time.Time) ([]jobs.LateOrder, error) {
	var out []jobs.LateOrder
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).LateOrderAlertRows(ctx, db.LateOrderAlertRowsParams{TenantID: pgconv.PgUUID(tenantID), Today: pgconv.PgDate(today)})
		for _, x := range rows {
			out = append(out, jobs.LateOrder{OrderID: uuid.UUID(x.ID.Bytes), SupplierID: uuid.UUID(x.SupplierID.Bytes), SupplierName: x.SupplierName,
				Number: docnumber.Format(docnumber.KindPurchaseOrder, x.NumberSeq), ExpectedOn: pgconv.TimeFromPgDate(x.ExpectedOn)})
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("purchase due scan repo: late orders: %w", err)
	}
	return out, nil
}

// ListDueBills lists the company's bills with money owed due by until (overdue included), the open opening
// payables among them (preflight M4), each with its bill date and its supplier's on-account payments not yet
// applied; a numberless opening with its kind (lane OA round 1).
func (r *DueScanRepository) ListDueBills(ctx context.Context, tenantID uuid.UUID, until time.Time) ([]jobs.DueBill, error) {
	var out []jobs.DueBill
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).DueBillAlertRows(ctx, db.DueBillAlertRowsParams{TenantID: pgconv.PgUUID(tenantID), Until: pgconv.PgDate(until)})
		for _, x := range rows {
			b := jobs.DueBill{SupplierID: uuid.UUID(x.SupplierID.Bytes), SupplierName: x.SupplierName, InvoiceNo: x.InvoiceNo,
				DueOn: pgconv.TimeFromPgDate(x.DueOn), OutstandingPaise: x.OutstandingPaise, OpeningKind: x.OpeningKind,
				BillDate: pgconv.TimeFromPgDate(x.BillDate), SupplierOnAccountPaise: x.SupplierOnAccountPaise}
			if x.Kind == query.PayableOpeningBill {
				b.OpeningPayableID = uuid.UUID(x.ID.Bytes)
			} else {
				b.BillID, b.Number = uuid.UUID(x.ID.Bytes), docnumber.Format(docnumber.KindBill, x.NumberSeq)
			}
			out = append(out, b)
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("purchase due scan repo: due bills: %w", err)
	}
	return out, nil
}

// ListChallansDueBack lists the company's open challans whose inputs are due back by until, overdue included.
func (r *DueScanRepository) ListChallansDueBack(ctx context.Context, tenantID uuid.UUID, until time.Time) ([]jobs.DueChallan, error) {
	var out []jobs.DueChallan
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ChallanReturnAlertRows(ctx, db.ChallanReturnAlertRowsParams{TenantID: pgconv.PgUUID(tenantID),
			SentBy: pgconv.PgDate(until.AddDate(0, 0, -jobwork.ReturnWindowDays))})
		for _, x := range rows {
			sent := pgconv.TimeFromPgDate(x.ChallanDate)
			out = append(out, jobs.DueChallan{ChallanID: uuid.UUID(x.ID.Bytes), JobWorkerID: uuid.UUID(x.JobWorkerID.Bytes), JobWorkerName: x.JobWorkerName,
				Number: docnumber.Format(docnumber.KindJobWork, x.NumberSeq), ChallanDate: sent, ReturnDueOn: sent.AddDate(0, 0, jobwork.ReturnWindowDays)})
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("purchase due scan repo: job work: %w", err)
	}
	return out, nil
}

// EmitIfNew writes the ledger row and the alert's outbox row in one transaction, unless the alert was
// already emitted for (kind, subject, key).
func (r *DueScanRepository) EmitIfNew(ctx context.Context, tenantID uuid.UUID, kind string, subjectID uuid.UUID, key string, evt integrationevents.Event) (bool, error) {
	var inserted bool
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		n, err := r.q.WithTx(tx).InsertPurchaseAlertEmission(ctx, db.InsertPurchaseAlertEmissionParams{TenantID: pgconv.PgUUID(tenantID),
			Kind: kind, SubjectID: pgconv.PgUUID(subjectID), EmissionKey: key, EmittedOn: pgconv.PgDate(evt.OccurredAt())})
		if err != nil || n == 0 {
			return err
		}
		inserted = true
		return messaging.PublishOutbox(ctx, tx, integrationevents.Topic, tenantID, []integrationevents.Event{evt})
	})
	if err != nil {
		return false, fmt.Errorf("purchase due scan repo: emit: %w", err)
	}
	return inserted, nil
}
