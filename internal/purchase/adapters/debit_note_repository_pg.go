package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// DebitNoteRepository is the pgx/sqlc-backed [debitnote.Repository].
type DebitNoteRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewDebitNoteRepository wires the repository.
func NewDebitNoteRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DebitNoteRepository {
	return &DebitNoteRepository{tx: tx, q: db.New(pool)}
}

var _ debitnote.Repository = (*DebitNoteRepository)(nil)

// Add persists a new note and drains its events; joins the surrounding transaction. A note lowers a bill or holds
// credit, its supplier's money, so it is refused unless the transaction holds the supplier's money lock
// ([ErrMoneyLockNotHeld]).
func (r *DebitNoteRepository) Add(ctx context.Context, d *debitnote.DebitNote) error {
	return runInTx(ctx, r.tx, d.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		if err := requireMoneyLock(ctx, tx, d.TenantID(), d.SupplierID()); err != nil {
			return err
		}
		id, err := parseID("debit note id", d.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", d.TenantID().String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", d.SupplierID())
		if err != nil {
			return err
		}
		by, err := parseID("created_by", d.CreatedBy().String())
		if err != nil {
			return err
		}
		var billID pgtype.UUID
		if d.BillID() != "" {
			b, perr := parseID("bill id", d.BillID())
			if perr != nil {
				return perr
			}
			billID = pgconv.PgUUID(b)
		}
		lines, err := marshalJSON(d.Lines())
		if err != nil {
			return err
		}
		seller, supplierParty, err := marshalParties(d.Parties())
		if err != nil {
			return err
		}
		cgst, sgst, igst := d.Heads()
		if err := r.q.WithTx(tx).InsertDebitNote(ctx, db.InsertDebitNoteParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), NumberSeq: d.NumberSeq(), SupplierID: pgconv.PgUUID(sup),
			BillID: billID, Reason: string(d.Reason()), SupplierCreditRef: d.SupplierCreditRef(), Lines: lines,
			TaxablePaise: d.Taxable(), CgstPaise: cgst, SgstPaise: sgst, IgstPaise: igst, AmountPaise: d.Amount(), Version: d.Version(),
			CreatedAt: pgconv.PgRequiredTimestamp(d.CreatedAt()), CreatedByMembershipID: pgconv.PgUUID(by),
			Status: string(d.Status()), FailureCode: string(d.Failure().Code), FailureBatchID: d.Failure().BatchID,
			FailedAt: pgconv.PgTimestamp(d.FailedAt()), RequestedAt: pgconv.PgRequiredTimestamp(d.RequestedAt()), UnappliedPaise: d.UnappliedPaise(),
			RoundOffPaise: d.RoundOff(), OverBillPaise: d.OverBillPaise(),
			Seller: seller, Supplier: supplierParty,
			NoteDate: pgconv.PgDate(d.NoteDate()), ReasonText: d.ReasonText(),
		}); err != nil {
			return fmt.Errorf("debit note repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, d.TenantID(), toAny(d.PullEvents()))
	})
}

// GetByID returns the note or [debitnote.ErrNotFound].
func (r *DebitNoteRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id debitnote.ID) (*debitnote.DebitNote, error) {
	var out *debitnote.DebitNote
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("debit note id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetDebitNoteByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return debitNoteLookupErr(err)
		}
		out, err = rowToDebitNote(row)
		return err
	})
	return out, err
}

// ListLiveOfSupplier returns the supplier's notes that have not failed, oldest first.
func (r *DebitNoteRepository) ListLiveOfSupplier(ctx context.Context, tenantID tenancy.ID, supplierID string) ([]*debitnote.DebitNote, error) {
	var out []*debitnote.DebitNote
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", supplierID)
		if err != nil {
			return err
		}
		rows, err := r.q.WithTx(tx).ListLiveDebitNotesOfSupplier(ctx, db.ListLiveDebitNotesOfSupplierParams{
			TenantID: pgconv.PgUUID(tid), SupplierID: pgconv.PgUUID(sup)})
		if err != nil {
			return fmt.Errorf("debit note repo: list of supplier: %w", err)
		}
		for _, row := range rows {
			d, err := rowToDebitNote(row)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// UpdateByID row-locks the note, runs mutator and persists what moved (the supplier's credit-note number, the
// saga's status, the credit not yet applied) with its events. The row lock keeps a write of the note's reference or
// status and a write of its money from losing each other's change; a change of its credit not yet applied is refused
// unless the transaction holds the supplier's money lock ([ErrMoneyLockNotHeld]).
func (r *DebitNoteRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id debitnote.ID, mutator func(*debitnote.DebitNote) (bool, error)) error {
	uid, err := parseID("debit note id", id.String())
	if err != nil {
		return err
	}
	var unappliedBefore int64
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*debitnote.DebitNote, error) {
			row, lerr := r.q.WithTx(tx).GetDebitNoteByIDForUpdate(ctx, pgconv.PgUUID(uid))
			if lerr != nil {
				return nil, debitNoteLookupErr(lerr)
			}
			unappliedBefore = row.UnappliedPaise
			return rowToDebitNote(row)
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, d *debitnote.DebitNote) error {
			if d.UnappliedPaise() != unappliedBefore {
				if merr := requireMoneyLock(ctx, tx, tenantID, d.SupplierID()); merr != nil {
					return merr
				}
			}
			var cancelledBy pgtype.UUID
			if by := d.Cancellation().By; by != "" {
				parsed, perr := parseID("cancelled_by", by.String())
				if perr != nil {
					return perr
				}
				cancelledBy = pgconv.PgUUID(parsed)
			}
			var creditTax []byte // null until the supplier's credit note is recorded
			if !d.SupplierCreditDate().IsZero() {
				encoded, merr := marshalJSON(d.SupplierCreditTax())
				if merr != nil {
					return merr
				}
				creditTax = encoded
			}
			if perr := r.q.WithTx(tx).UpdateDebitNote(ctx, db.UpdateDebitNoteParams{
				ID: pgconv.PgUUID(uid), SupplierCreditRef: d.SupplierCreditRef(), Version: d.Version(), Status: string(d.Status()),
				FailureCode: string(d.Failure().Code), FailureBatchID: d.Failure().BatchID, FailedAt: pgconv.PgTimestamp(d.FailedAt()),
				RequestedAt: pgconv.PgRequiredTimestamp(d.RequestedAt()), UnappliedPaise: d.UnappliedPaise(),
				SupplierCreditDate: pgconv.PgDate(d.SupplierCreditDate()), SupplierCreditPaise: pgconv.ZeroToNil(d.SupplierCreditPaise()), SupplierCreditTax: creditTax,
				CancelledAt: pgconv.PgTimestamp(d.Cancellation().At), CancelReason: d.Cancellation().Reason, CancelledByMembershipID: cancelledBy,
			}); perr != nil {
				return fmt.Errorf("debit note repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(d.PullEvents()))
		})
}

func paiseOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func debitNoteLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return debitnote.ErrNotFound
	}
	return fmt.Errorf("debit note repo: get: %w", err)
}

func rowToDebitNote(row db.PurchaseDebitNote) (*debitnote.DebitNote, error) {
	var lines []debitnote.Line
	if err := json.Unmarshal(row.Lines, &lines); err != nil {
		return nil, fmt.Errorf("debit note repo: lines: %w", err)
	}
	var creditTax []debitnote.CreditNoteTax
	if row.SupplierCreditTax != nil {
		if err := json.Unmarshal(row.SupplierCreditTax, &creditTax); err != nil {
			return nil, fmt.Errorf("debit note repo: supplier credit tax: %w", err)
		}
	}
	parties, err := partiesFrom(row.Seller, row.Supplier)
	if err != nil {
		return nil, fmt.Errorf("debit note repo: %w", err)
	}
	billID := ""
	if row.BillID.Valid {
		billID = pgconv.UUIDFromPg(row.BillID).String()
	}
	return debitnote.UnmarshalFromDB(debitnote.Snapshot{Parties: parties,
		ID: debitnote.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), BillID: billID,
		Reason: debitnote.Reason(row.Reason), SupplierCreditRef: row.SupplierCreditRef, SupplierCreditDate: pgconv.TimeFromPgDate(row.SupplierCreditDate),
		SupplierCreditPaise: paiseOrZero(row.SupplierCreditPaise), SupplierCreditTax: creditTax, NoteDate: pgconv.TimeFromPgDate(row.NoteDate), ReasonText: row.ReasonText, Status: debitnote.Status(row.Status),
		Failure: debitnote.Failure{Code: debitnote.FailureCode(row.FailureCode), BatchID: row.FailureBatchID}, FailedAt: pgconv.TimeFromPg(row.FailedAt),
		RequestedAt: pgconv.TimeFromPg(row.RequestedAt), Lines: lines, RoundOffPaise: row.RoundOffPaise, OverBillPaise: row.OverBillPaise, UnappliedPaise: row.UnappliedPaise, Version: row.Version,
		Cancellation: debitnote.Cancellation{Reason: row.CancelReason, By: optionalMembership(row.CancelledByMembershipID), At: pgconv.TimeFromPg(row.CancelledAt)},
		CreatedAt:    pgconv.TimeFromPg(row.CreatedAt), CreatedBy: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
	}), nil
}
