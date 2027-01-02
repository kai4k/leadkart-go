package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// BillRepository is the pgx/sqlc-backed [bill.Repository].
type BillRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewBillRepository wires the repository.
func NewBillRepository(pool *pgxpool.Pool, tx *pg.Transactor) *BillRepository {
	return &BillRepository{tx: tx, q: db.New(pool)}
}

var _ bill.Repository = (*BillRepository)(nil)

// uqBillInvoice is the unique (tenant, invoice_key, fiscal_year, supplier) index over live bills (migration 20261230110000).
const uqBillInvoice = "uq_purchase_bills_live_invoice"

// Add persists a new bill and drains its events; joins the surrounding transaction. The same supplier
// invoice entered twice in a fiscal year is [bill.ErrDuplicate].
func (r *BillRepository) Add(ctx context.Context, b *bill.Bill) error {
	return runInTx(ctx, r.tx, b.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := parseID("bill id", b.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", b.TenantID().String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", b.SupplierID())
		if err != nil {
			return err
		}
		by, err := parseID("created_by", b.CreatedBy().String())
		if err != nil {
			return err
		}
		lines, err := marshalJSON(b.Lines())
		if err != nil {
			return err
		}
		charges, err := marshalJSON(append([]bill.Charge{}, b.Charges()...)) // [] and never null when there are none
		if err != nil {
			return err
		}
		supplierParty, err := marshalJSON(b.Supplier())
		if err != nil {
			return err
		}
		tax := b.Tax()
		if err := r.q.WithTx(tx).InsertBill(ctx, db.InsertBillParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), NumberSeq: b.NumberSeq(), SupplierID: pgconv.PgUUID(sup),
			InvoiceNo: b.InvoiceNo(), InvoiceKey: b.InvoiceKey(), FiscalYear: b.FiscalYear(), BillDate: pgconv.PgDate(b.BillDate()),
			DueOn: pgconv.PgDate(b.DueOn()), Review: string(b.Review()), ItcEligible: b.ITCEligible(),
			SupplierState: b.SupplierState(), CompanyState: b.CompanyState(), Lines: lines, TaxablePaise: b.Taxable(),
			CgstPaise: tax.CGST, SgstPaise: tax.SGST, IgstPaise: tax.IGST, RoundOffPaise: b.RoundOff(), TotalPaise: b.Total(), PaidPaise: b.Paid(),
			DebitedPaise: b.Debited(), OutstandingPaise: b.Outstanding(), Version: b.Version(),
			CreatedAt: pgconv.PgRequiredTimestamp(b.CreatedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(b.UpdatedAt()), CreatedByMembershipID: pgconv.PgUUID(by),
			Charges: charges, DiscountPaise: b.Discount(), ChargesTaxablePaise: b.ChargesTaxable(), ChargesExemptPaise: b.ChargesExempt(), TcsPaise: b.TCS(),
			Supplier: supplierParty,
		}); err != nil {
			if isUnique(err, uqBillInvoice) {
				return bill.ErrDuplicate
			}
			return fmt.Errorf("bill repo: insert: %w", err)
		}
		// the receipts the bill covers, in the same transaction and one statement: a receipt's bills are
		// read by key
		seen := map[string]bool{}
		var grns []pgtype.UUID
		for _, l := range b.Lines() {
			if seen[l.GRNID] {
				continue
			}
			seen[l.GRNID] = true
			grn, perr := parseID("goods receipt id", l.GRNID)
			if perr != nil {
				return perr
			}
			grns = append(grns, pgconv.PgUUID(grn))
		}
		if len(grns) > 0 {
			if err := r.q.WithTx(tx).InsertBillReceipts(ctx, db.InsertBillReceiptsParams{TenantID: pgconv.PgUUID(tid), GrnIds: grns,
				BillID: pgconv.PgUUID(id), CreatedAt: pgconv.PgRequiredTimestamp(b.CreatedAt()), CreatedByMembershipID: pgconv.PgUUID(by)}); err != nil {
				return fmt.Errorf("bill repo: link receipts: %w", err)
			}
		}
		return drainEvents(ctx, tx, b.TenantID(), toAny(b.PullEvents()))
	})
}

// GetByID returns the bill or [bill.ErrNotFound].
func (r *BillRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id bill.ID) (*bill.Bill, error) {
	var out *bill.Bill
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("bill id", id.String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetBillByID(ctx, db.GetBillByIDParams{ID: pgconv.PgUUID(uid), TenantID: pgconv.PgUUID(tid)})
		if err != nil {
			return billLookupErr(err)
		}
		out, err = rowToBill(row)
		return err
	})
	return out, err
}

// ListLiveByReceipts returns the supplier's live bills that bill a line of one of the receipts.
func (r *BillRepository) ListLiveByReceipts(ctx context.Context, tenantID tenancy.ID, supplierID string, grnIDs []string) ([]*bill.Bill, error) {
	var out []*bill.Bill
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", supplierID)
		if err != nil {
			return err
		}
		rows, err := r.q.WithTx(tx).ListLiveBillsByReceipts(ctx, db.ListLiveBillsByReceiptsParams{
			TenantID: pgconv.PgUUID(tid), SupplierID: pgconv.PgUUID(sup), GrnIds: grnIDs})
		if err != nil {
			return fmt.Errorf("bill repo: list by receipts: %w", err)
		}
		for _, row := range rows {
			b, err := rowToBill(row)
			if err != nil {
				return err
			}
			out = append(out, b)
		}
		return nil
	})
	return out, err
}

// ListInvoices answers which of the suppliers' invoices with one of the keys have a live bill.
func (r *BillRepository) ListInvoices(ctx context.Context, tenantID tenancy.ID, supplierIDs, invoiceKeys []string) ([]bill.Invoice, error) {
	var out []bill.Invoice
	if len(supplierIDs) == 0 || len(invoiceKeys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	sups, err := pgconv.ParseUUIDs("supplier id", supplierIDs)
	if err != nil {
		return nil, err
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListBilledInvoices(ctx, db.ListBilledInvoicesParams{TenantID: tid, InvoiceKeys: invoiceKeys, SupplierIds: sups})
		if qerr != nil {
			return fmt.Errorf("bill repo: list invoices: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, bill.Invoice{SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), Key: row.InvoiceKey, FiscalYear: row.FiscalYear})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ExistsInvoice reports whether the supplier's invoice was already entered in the fiscal year.
func (r *BillRepository) ExistsInvoice(ctx context.Context, tenantID tenancy.ID, supplierID, invoiceKey, fiscalYear string) (bool, error) {
	var entered bool
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", supplierID)
		if err != nil {
			return err
		}
		entered, err = r.q.WithTx(tx).BillInvoiceExists(ctx, db.BillInvoiceExistsParams{
			TenantID: pgconv.PgUUID(tid), SupplierID: pgconv.PgUUID(sup), InvoiceKey: invoiceKey, FiscalYear: fiscalYear})
		return err
	})
	return entered, err
}

// UpdateByID row-locks the bill, runs mutator and persists the settlement with its events. The row lock keeps a
// write of the review and a write of the money from losing each other's change; a change of the bill's money (paid,
// debited, outstanding) is refused unless the transaction holds the supplier's money lock ([ErrMoneyLockNotHeld]).
func (r *BillRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id bill.ID, mutator func(*bill.Bill) (bool, error)) error {
	uid, err := parseID("bill id", id.String())
	if err != nil {
		return err
	}
	tid, err := parseID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	var before billMoney
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*bill.Bill, error) {
			row, lerr := r.q.WithTx(tx).GetBillByIDForUpdate(ctx, db.GetBillByIDForUpdateParams{ID: pgconv.PgUUID(uid), TenantID: pgconv.PgUUID(tid)})
			if lerr != nil {
				return nil, billLookupErr(lerr)
			}
			b, cerr := rowToBill(row)
			if cerr != nil {
				return nil, cerr
			}
			before = moneyOfBill(b)
			return b, nil
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, b *bill.Bill) error {
			if moneyOfBill(b) != before {
				if merr := requireMoneyLock(ctx, tx, tenantID, b.SupplierID()); merr != nil {
					return merr
				}
			}
			var acceptedBy pgtype.UUID
			if by := b.VarianceAcceptedBy(); by != "" {
				parsed, perr := parseID("variance_accepted_by", by.String())
				if perr != nil {
					return perr
				}
				acceptedBy = pgconv.PgUUID(parsed)
			}
			var cancelledBy pgtype.UUID
			if by := b.Cancellation().By; by != "" {
				parsed, perr := parseID("cancelled_by", by.String())
				if perr != nil {
					return perr
				}
				cancelledBy = pgconv.PgUUID(parsed)
			}
			events := b.PullEvents()
			if slices.ContainsFunc(events, func(e bill.Event) bool { _, revised := e.(bill.Revised); return revised }) {
				if perr := r.revise(ctx, tx, uid, tid, b); perr != nil {
					return perr
				}
			}
			if perr := r.q.WithTx(tx).UpdateBillState(ctx, db.UpdateBillStateParams{
				ID: pgconv.PgUUID(uid), TenantID: pgconv.PgUUID(tid), Review: string(b.Review()), PaidPaise: b.Paid(), DebitedPaise: b.Debited(),
				OutstandingPaise: b.Outstanding(), Version: b.Version(), UpdatedAt: pgconv.PgRequiredTimestamp(b.UpdatedAt()),
				VarianceAcceptedByMembershipID: acceptedBy, VarianceAcceptedAt: pgconv.PgTimestamp(b.VarianceAcceptedAt()),
				Status: string(b.Status()), CancelReason: b.Cancellation().Reason,
				CancelledAt: pgconv.PgTimestamp(b.Cancellation().At), CancelledByMembershipID: cancelledBy,
			}); perr != nil {
				return fmt.Errorf("bill repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(events))
		})
}

// billMoney is what of a bill is its supplier's money.
type billMoney struct{ paid, debited, outstanding int64 }

func moneyOfBill(b *bill.Bill) billMoney {
	return billMoney{paid: b.Paid(), debited: b.Debited(), outstanding: b.Outstanding()}
}

func billLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return bill.ErrNotFound
	}
	return fmt.Errorf("bill repo: get: %w", err)
}

// optionalMembership is a nullable membership column as the domain holds an optional author: "" for NULL.
func optionalMembership(p pgtype.UUID) memberid.ID {
	return memberid.ID(optionalID(p))
}

func rowToBill(row db.PurchaseBill) (*bill.Bill, error) {
	var lines []bill.Line
	if err := json.Unmarshal(row.Lines, &lines); err != nil {
		return nil, fmt.Errorf("bill repo: lines: %w", err)
	}
	var charges []bill.Charge
	if err := json.Unmarshal(row.Charges, &charges); err != nil {
		return nil, fmt.Errorf("bill repo: charges: %w", err)
	}
	var supplierParty company.Supplier
	if err := json.Unmarshal(row.Supplier, &supplierParty); err != nil {
		return nil, fmt.Errorf("bill repo: supplier: %w", err)
	}
	var revisedBy []memberid.ID
	for _, id := range row.RevisedByMembershipIds {
		revisedBy = append(revisedBy, optionalMembership(id))
	}
	return bill.UnmarshalFromDB(bill.Snapshot{Supplier: supplierParty,
		ID: bill.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), InvoiceNo: row.InvoiceNo,
		InvoiceKey: row.InvoiceKey, FiscalYear: row.FiscalYear, BillDate: pgconv.TimeFromPgDate(row.BillDate),
		DueOn: pgconv.TimeFromPgDate(row.DueOn), Review: bill.Review(row.Review), ITCEligible: row.ItcEligible,
		SupplierState: row.SupplierState, CompanyState: row.CompanyState, Lines: lines,
		Tax:     bill.Tax{CGST: row.CgstPaise, SGST: row.SgstPaise, IGST: row.IgstPaise},
		Taxable: row.TaxablePaise, RoundOff: row.RoundOffPaise, Charges: charges, Discount: row.DiscountPaise,
		ChargesTaxable: row.ChargesTaxablePaise, ChargesExempt: row.ChargesExemptPaise, TCS: row.TcsPaise, Paid: row.PaidPaise, Debited: row.DebitedPaise, Outstanding: row.OutstandingPaise,
		VarianceAcceptedBy: optionalMembership(row.VarianceAcceptedByMembershipID), VarianceAcceptedAt: pgconv.TimeFromPg(row.VarianceAcceptedAt),
		RevisedBy: revisedBy,
		Version:   row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		Status:    bill.Status(row.Status), Cancellation: bill.Cancellation{Reason: row.CancelReason,
			By: optionalMembership(row.CancelledByMembershipID), At: pgconv.TimeFromPg(row.CancelledAt)},
	}), nil
}

// revise writes what a held bill entered again changed.
func (r *BillRepository) revise(ctx context.Context, tx pgx.Tx, id, tid uuid.UUID, b *bill.Bill) error {
	by := []pgtype.UUID{} // not nil: the column is NOT NULL
	for _, m := range b.RevisedBy() {
		id, err := parseID("revised_by", m.String())
		if err != nil {
			return err
		}
		by = append(by, pgconv.PgUUID(id))
	}
	lines, err := marshalJSON(b.Lines())
	if err != nil {
		return err
	}
	charges, err := marshalJSON(append([]bill.Charge{}, b.Charges()...))
	if err != nil {
		return err
	}
	supplierParty, err := marshalJSON(b.Supplier())
	if err != nil {
		return err
	}
	tax := b.Tax()
	err = r.q.WithTx(tx).ReviseBill(ctx, db.ReviseBillParams{
		ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), InvoiceNo: b.InvoiceNo(), InvoiceKey: b.InvoiceKey(), FiscalYear: b.FiscalYear(),
		BillDate: pgconv.PgDate(b.BillDate()), DueOn: pgconv.PgDate(b.DueOn()), ItcEligible: b.ITCEligible(),
		SupplierState: b.SupplierState(), CompanyState: b.CompanyState(), Lines: lines, TaxablePaise: b.Taxable(),
		CgstPaise: tax.CGST, SgstPaise: tax.SGST, IgstPaise: tax.IGST, RoundOffPaise: b.RoundOff(), TotalPaise: b.Total(),
		Charges: charges, DiscountPaise: b.Discount(), ChargesTaxablePaise: b.ChargesTaxable(), ChargesExemptPaise: b.ChargesExempt(), TcsPaise: b.TCS(),
		Supplier: supplierParty, RevisedByMembershipIds: by,
	})
	if isUnique(err, uqBillInvoice) {
		return bill.ErrDuplicate
	}
	if err != nil {
		return fmt.Errorf("bill repo: revise: %w", err)
	}
	return nil
}
