// Package purchasetest holds Purchase probes and fixtures for tests in other packages.
//
// Every function goes through a shipped [db.Queries] method inside the tenant-scoped transaction
// the caller holds ([pg.Transactor.WithinTxPgxTenant]), so a test never writes SQL.
package purchasetest

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
)

// OpeningRow is one opening payable of [InsertOpeningPayables]: a bill (terms given) or an
// on-account credit (a negative open amount), with no bill amount, as an import's chunk writes it.
type OpeningRow struct {
	ID, SupplierID, Kind, Number string
	BillDate, DueOn              time.Time
	TermsDays                    int32
	OpenPaise                    int64
}

// InsertOpeningPayables writes the rows in one statement, the way an import chunk does, authored by
// the member and tied to the import.
func InsertOpeningPayables(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, importID, memberID string, rows []OpeningRow) error {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return err
	}
	imp, err := pgconv.ParseUUID("import id", importID)
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("member id", memberID)
	if err != nil {
		return err
	}
	now := pgconv.PgRequiredTimestamp(time.Now())
	p := db.InsertOpeningPayablesParams{TenantID: tid}
	for _, r := range rows {
		id, err := pgconv.ParseUUID("opening id", r.ID)
		if err != nil {
			return err
		}
		sup, err := pgconv.ParseUUID("supplier id", r.SupplierID)
		if err != nil {
			return err
		}
		p.Ids = append(p.Ids, id)
		p.SupplierIds = append(p.SupplierIds, sup)
		p.Kinds = append(p.Kinds, r.Kind)
		p.Numbers = append(p.Numbers, r.Number)
		p.BillDates = append(p.BillDates, pgconv.PgDate(r.BillDate))
		p.DueOns = append(p.DueOns, pgconv.PgDate(r.DueOn))
		p.TermsDays = append(p.TermsDays, r.TermsDays)
		p.HasBillAmount = append(p.HasBillAmount, false)
		p.BillAmounts = append(p.BillAmounts, 0)
		p.OpenPaise = append(p.OpenPaise, r.OpenPaise)
		p.ImportIds = append(p.ImportIds, imp)
		p.SourceKeys = append(p.SourceKeys, "")
		p.CreatedAts = append(p.CreatedAts, now)
		p.CreatedBys = append(p.CreatedBys, by)
		p.OperatorPersonIds = append(p.OperatorPersonIds, pgtype.UUID{})
	}
	return db.New(tx).InsertOpeningPayables(ctx, p)
}

// NewOpeningID is a fresh opening payable id.
func NewOpeningID() string { return uuid.NewString() }

// BackdateReceiptRequest moves a receipt's stock request back by d, as if Inventory had not
// answered for that long: the shipped read-modify-write with every other column carried across.
func BackdateReceiptRequest(ctx context.Context, tx pgx.Tx, receiptID string, d time.Duration) error {
	id, err := pgconv.ParseUUID("receipt id", receiptID)
	if err != nil {
		return err
	}
	q := db.New(tx)
	g, err := q.GetGoodsReceiptByIDForUpdate(ctx, id)
	if err != nil {
		return fmt.Errorf("read receipt %s: %w", receiptID, err)
	}
	return q.UpdateGoodsReceipt(ctx, db.UpdateGoodsReceiptParams{
		ID: g.ID, Billing: g.Billing, Lines: g.Lines, Version: g.Version, Status: g.Status,
		FailureCode: g.FailureCode, FailureLineNo: g.FailureLineNo, FailureField: g.FailureField,
		FailureFieldCode: g.FailureFieldCode, FailedAt: g.FailedAt,
		RequestedAt:  pgconv.PgRequiredTimestamp(g.RequestedAt.Time.Add(-d)),
		CancelReason: g.CancelReason, CancelRequestedAt: g.CancelRequestedAt,
		CancelRequestedByMembershipID: g.CancelRequestedByMembershipID, CancelAttemptID: g.CancelAttemptID,
		CancelStep: g.CancelStep, CancelMaterialsOut: g.CancelMaterialsOut, CancelFailureCode: g.CancelFailureCode,
		CancelFailureBatchID: g.CancelFailureBatchID, CancelFailureBatchNumber: g.CancelFailureBatchNumber,
		CancelFailureShortQty: g.CancelFailureShortQty, CancelledAt: g.CancelledAt, ReleasedBillIds: g.ReleasedBillIds,
	})
}

// BackdateDebitNoteRequest is [BackdateReceiptRequest] for a debit note.
func BackdateDebitNoteRequest(ctx context.Context, tx pgx.Tx, noteID string, d time.Duration) error {
	id, err := pgconv.ParseUUID("note id", noteID)
	if err != nil {
		return err
	}
	q := db.New(tx)
	n, err := q.GetDebitNoteByIDForUpdate(ctx, id)
	if err != nil {
		return fmt.Errorf("read note %s: %w", noteID, err)
	}
	return q.UpdateDebitNote(ctx, db.UpdateDebitNoteParams{
		ID: n.ID, SupplierCreditRef: n.SupplierCreditRef, Version: n.Version, Status: n.Status,
		FailureCode: n.FailureCode, FailureBatchID: n.FailureBatchID, FailedAt: n.FailedAt,
		RequestedAt:    pgconv.PgRequiredTimestamp(n.RequestedAt.Time.Add(-d)),
		UnappliedPaise: n.UnappliedPaise,
	})
}
