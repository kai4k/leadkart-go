package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

var _ query.StandardReportReader = (*ReportReader)(nil)

type reportBinds struct {
	tenant, customer, seller pgtype.UUID
	leads                    []pgtype.UUID
	limit                    int32
}

func bindReport(tid tenancy.ID, f query.StandardReportFilter) (b reportBinds, err error) {
	b.limit = int32(f.Limit) //nolint:gosec // at most a report's rows + 1
	if b.tenant, err = pgconv.ParseUUID("tenant id", tid.String()); err != nil {
		return b, err
	}
	if b.leads, err = pgconv.ParseUUIDs("scoped lead id", f.LeadIDs); err != nil {
		return b, err
	}
	if f.CustomerID != "" {
		if b.customer, err = pgconv.ParseUUID("customer id", f.CustomerID); err != nil {
			return b, err
		}
	}
	if f.SellerID != "" {
		b.seller, err = pgconv.ParseUUID("seller id", f.SellerID)
	}
	return b, err
}

// readReport runs one report statement in the tenant's transaction.
//
// arch-test:bare-any-generic — the row type of whichever statement runs
func readReport[T any](ctx context.Context, r *ReportReader, tid tenancy.ID, f query.StandardReportFilter,
	read func(context.Context, *db.Queries, reportBinds) ([]T, error),
) (rows []T, err error) {
	b, err := bindReport(tid, f)
	if err != nil {
		return nil, fmt.Errorf("orders standard report: %w", err)
	}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		rows, err = read(ctx, r.q.WithTx(tx), b)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("orders standard report: %w", err)
	}
	return rows, nil
}

// ReportInvoices satisfies [query.StandardReportReader].
func (r *ReportReader) ReportInvoices(ctx context.Context, tid tenancy.ID, f query.StandardReportFilter) ([]query.ReportSaleDoc, error) {
	rows, err := readReport(ctx, r, tid, f, func(ctx context.Context, q *db.Queries, b reportBinds) ([]db.ListReportInvoicesRow, error) {
		return q.ListReportInvoices(ctx, db.ListReportInvoicesParams{
			TenantID: b.tenant, PeriodStart: pgconv.PgRequiredTimestamp(f.Start), PeriodEnd: pgconv.PgRequiredTimestamp(f.End),
			RestrictLeads: f.RestrictLeads, LeadIds: b.leads, CustomerLeadID: b.customer, SellerID: b.seller, RowLimit: b.limit,
			ScheduledOnly: f.ScheduledOnly,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]query.ReportSaleDoc, len(rows))
	for i, v := range rows {
		d := query.ReportSaleDoc{
			Kind: string(invoicenumber.KindInvoice), ID: stringFromPgUUID(v.ID), OrderID: stringFromPgUUID(v.OrderID),
			Number: v.NumberDisplay, IssuedAt: v.IssuedAt.Time, Cancelled: v.Cancelled,
			CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), CustomerName: v.BuyerName,
			PlaceOfSupply: v.PlaceOfSupply, CompanyState: v.CompanyStateCode, SellerID: stringFromPgUUID(v.SellerMembershipID),
		}
		if err := setBuyer(&d, v.Buyer); err != nil {
			return nil, err
		}
		if d.Items, err = unmarshalLineItems(v.LineItems); err != nil {
			return nil, err
		}
		out[i] = d
	}
	return out, nil
}

// ReportNotes satisfies [query.StandardReportReader].
func (r *ReportReader) ReportNotes(ctx context.Context, tid tenancy.ID, f query.StandardReportFilter) ([]query.ReportSaleDoc, error) {
	rows, err := readReport(ctx, r, tid, f, func(ctx context.Context, q *db.Queries, b reportBinds) ([]db.ListReportNotesRow, error) {
		return q.ListReportNotes(ctx, db.ListReportNotesParams{
			TenantID: b.tenant, PeriodStart: pgconv.PgRequiredTimestamp(f.Start), PeriodEnd: pgconv.PgRequiredTimestamp(f.End),
			RestrictLeads: f.RestrictLeads, LeadIds: b.leads, CustomerLeadID: b.customer, SellerID: b.seller, RowLimit: b.limit,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]query.ReportSaleDoc, len(rows))
	for i, v := range rows {
		d := query.ReportSaleDoc{
			Kind: v.NumberKind, ID: stringFromPgUUID(v.ID), OrderID: stringFromPgUUID(v.OrderID),
			Number: v.NumberDisplay, IssuedAt: v.IssuedAt.Time,
			CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), CustomerName: v.BuyerName,
			PlaceOfSupply: v.PlaceOfSupply, CompanyState: v.CompanyStateCode, SellerID: stringFromPgUUID(v.SellerMembershipID),
		}
		if err := setBuyer(&d, v.Buyer); err != nil {
			return nil, err
		}
		if d.Items, err = unmarshalLineItems(v.LineItems); err != nil {
			return nil, err
		}
		if d.Credits, err = unmarshalCreditLines(v.Lines); err != nil {
			return nil, err
		}
		// a debit note puts back out what the note it reverses took in; its lines are that note's, in order
		reversed, err := unmarshalCreditLines(v.ReversedLines)
		if err != nil {
			return nil, err
		}
		for li, l := range reversed {
			for _, r := range l.Returns {
				r.Qty = -r.Qty
				d.Credits[li].Returns = append(d.Credits[li].Returns, r)
			}
		}
		out[i] = d
	}
	return out, nil
}

// setBuyer fills the buyer's particulars from the invoice's snapshot.
func setBuyer(d *query.ReportSaleDoc, raw []byte) error {
	var b jsonBuyer
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &b); err != nil {
			return fmt.Errorf("orders standard report: buyer: %w", err)
		}
	}
	var address []string
	for _, part := range []string{b.AddressLine1, b.AddressLine2, b.City, b.District, b.Pincode} {
		if part != "" {
			address = append(address, part)
		}
	}
	d.BuyerAddress, d.District, d.DrugLicences = strings.Join(address, ", "), b.District, b.DrugLicenceNumbers
	return nil
}

// SchemeNames satisfies [query.StandardReportReader].
func (r *ReportReader) SchemeNames(ctx context.Context, tid tenancy.ID, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	schemes, err := pgconv.ParseUUIDs("scheme id", ids)
	if err != nil {
		return nil, fmt.Errorf("orders standard report: %w", err)
	}
	rows, err := readReport(ctx, r, tid, query.StandardReportFilter{}, func(ctx context.Context, q *db.Queries, b reportBinds) ([]db.ListReportSchemeNamesRow, error) {
		return q.ListReportSchemeNames(ctx, db.ListReportSchemeNamesParams{TenantID: b.tenant, Ids: schemes})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, v := range rows {
		out[stringFromPgUUID(v.ID)] = v.Name
	}
	return out, nil
}

// Collections satisfies [query.StandardReportReader].
func (r *ReportReader) Collections(ctx context.Context, tid tenancy.ID, f query.StandardReportFilter) ([]query.CollectionRow, error) {
	rows, err := readReport(ctx, r, tid, f, func(ctx context.Context, q *db.Queries, b reportBinds) ([]db.ListReportCollectionsRow, error) {
		return q.ListReportCollections(ctx, db.ListReportCollectionsParams{
			TenantID: b.tenant, FromDay: pgconv.PgDate(f.From), ToDay: pgconv.PgDate(f.To),
			RestrictLeads: f.RestrictLeads, LeadIds: b.leads, CustomerLeadID: b.customer, RowLimit: b.limit,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]query.CollectionRow, len(rows))
	for i, v := range rows {
		out[i] = query.CollectionRow{
			ID: stringFromPgUUID(v.ID), CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), OrderID: stringFromPgUUID(v.OrderID),
			Day: pgconv.TimeFromPgDate(v.ReceivedOn), Method: v.Method, AmountPaise: v.AmountPaise,
			AppliedPaise: v.AmountPaise - v.OnAccountPaise - v.RefundedPaise, OnAccountPaise: v.OnAccountPaise,
			RefundedPaise: v.RefundedPaise, RecordedByID: stringFromPgUUID(v.CreatedByMembershipID),
		}
		if v.NumberKey != nil {
			out[i].Number = *v.NumberKey
		}
	}
	return out, nil
}

// Approvals satisfies [query.StandardReportReader].
func (r *ReportReader) Approvals(ctx context.Context, tid tenancy.ID, f query.StandardReportFilter, offsetMinutes int) ([]query.ApprovalReportRow, error) {
	rows, err := readReport(ctx, r, tid, f, func(ctx context.Context, q *db.Queries, b reportBinds) ([]db.ListReportApprovalsRow, error) {
		return q.ListReportApprovals(ctx, db.ListReportApprovalsParams{
			TenantID: b.tenant, PeriodStart: pgconv.PgRequiredTimestamp(f.Start), PeriodEnd: pgconv.PgRequiredTimestamp(f.End),
			RestrictLeads: f.RestrictLeads, LeadIds: b.leads, CustomerLeadID: b.customer, RowLimit: b.limit,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]query.ApprovalReportRow, len(rows))
	for i, v := range rows {
		out[i] = query.ApprovalReportRow{
			ID: stringFromPgUUID(v.ID), Kind: v.Kind, Day: expiry.BusinessDay(v.CreatedAt.Time, offsetMinutes),
			CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), OrderID: stringFromPgUUID(v.OrderID), Document: v.SubjectRef,
			Requested: v.RequestedValue, State: v.State,
			RequestedByID: stringFromPgUUID(v.CreatedByMembershipID), DecidedByID: stringFromPgUUID(v.DecidedByMembershipID),
		}
		if v.InvoiceNumber != nil {
			out[i].Document = *v.InvoiceNumber
		}
		if v.WrittenOffPaise != nil {
			out[i].WrittenOffPaise = *v.WrittenOffPaise
		}
	}
	return out, nil
}

// ChequeBounces satisfies [query.StandardReportReader].
func (r *ReportReader) ChequeBounces(ctx context.Context, tid tenancy.ID, f query.StandardReportFilter) ([]query.ChequeBounceRow, error) {
	rows, err := readReport(ctx, r, tid, f, func(ctx context.Context, q *db.Queries, b reportBinds) ([]db.ListReportChequeBouncesRow, error) {
		return q.ListReportChequeBounces(ctx, db.ListReportChequeBouncesParams{
			TenantID: b.tenant, FromDay: pgconv.PgDate(f.From), ToDay: pgconv.PgDate(f.To),
			RestrictLeads: f.RestrictLeads, LeadIds: b.leads, CustomerLeadID: b.customer, RowLimit: b.limit,
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]query.ChequeBounceRow, len(rows))
	for i, v := range rows {
		day := func(d pgtype.Date) time.Time {
			if !d.Valid {
				return time.Time{}
			}
			return pgconv.TimeFromPgDate(d)
		}
		out[i] = query.ChequeBounceRow{
			ID: stringFromPgUUID(v.ID), CustomerLeadID: stringFromPgUUID(v.CustomerLeadID), ChequeNumber: v.ChequeNumber,
			Bank: v.DraweeBank, AmountPaise: v.AmountPaise, Presentation: int(v.Presentation), Reason: v.Reason,
			Section138: v.S138Eligible, MemoOn: day(v.MemoReceivedOn), NoticeSentOn: day(v.NoticeSentOn),
			SettledOn: day(v.SettledOn), ComplaintOn: day(v.ComplaintFiledOn),
		}
	}
	return out, nil
}
