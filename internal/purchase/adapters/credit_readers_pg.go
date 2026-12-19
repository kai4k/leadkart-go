package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// CreditReader is the [query.CreditApplicationReader] and the [query.SupplierCreditReader] of the module: the
// credit-application lists and a supplier's credits to apply.
type CreditReader struct{ *Reader }

var (
	_ query.CreditApplicationReader = CreditReader{}
	_ query.SupplierCreditReader    = CreditReader{}
)

// ListPage lists one supplier's, source's or target's credit applications and reversals, newest first, each read
// by the statement of its filter (the query handler admits exactly one).
func (r CreditReader) ListPage(ctx context.Context, tenantID tenant.ID, f query.CreditApplicationFilter,
	p query.Page) (pagination.Page[query.CreditApplicationRow], error) {
	var key string
	switch {
	case f.PartyID != "":
		key = f.PartyID
	case f.SourceID != "":
		key = f.SourceID
	default:
		key = f.TargetID
	}
	id, err := parseID("credit application filter", key)
	if err != nil {
		return pagination.Page[query.CreditApplicationRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, f.Filtered(pagination.BindTenant(pagination.ListPurchaseCreditApps, tenantID)), p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, cur pgtype.UUID) ([]query.CreditApplicationRow, error) {
		rows, qerr := listCreditApplications(ctx, q, f, tid, pgconv.PgUUID(id), at, cur, limit(p))
		out := make([]query.CreditApplicationRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, creditApplicationRow(x))
		}
		return out, qerr
	}, func(x query.CreditApplicationRow) pagination.Cursor {
		return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID}
	})
}

// listCreditApplications runs the statement of the filter set: the three statements answer the same columns.
func listCreditApplications(ctx context.Context, q *db.Queries, f query.CreditApplicationFilter, tid, id pgtype.UUID, at pgtype.Timestamptz,
	cur pgtype.UUID, n int32) ([]db.ListCreditApplicationsByPartyRow, error) {
	switch {
	case f.PartyID != "":
		return q.ListCreditApplicationsByParty(ctx, db.ListCreditApplicationsByPartyParams{TenantID: tid, PartyID: id, CursorCreatedAt: at, CursorID: cur, RowLimit: n})
	case f.SourceID != "":
		rows, err := q.ListCreditApplicationsBySource(ctx, db.ListCreditApplicationsBySourceParams{TenantID: tid, SourceID: id, CursorCreatedAt: at, CursorID: cur, RowLimit: n})
		return sameRows(rows, func(x db.ListCreditApplicationsBySourceRow) db.ListCreditApplicationsByPartyRow {
			return db.ListCreditApplicationsByPartyRow(x)
		}), err
	default:
		rows, err := q.ListCreditApplicationsByTarget(ctx, db.ListCreditApplicationsByTargetParams{TenantID: tid, TargetID: id, CursorCreatedAt: at, CursorID: cur, RowLimit: n})
		return sameRows(rows, func(x db.ListCreditApplicationsByTargetRow) db.ListCreditApplicationsByPartyRow {
			return db.ListCreditApplicationsByPartyRow(x)
		}), err
	}
}

// sameRows converts the rows of one list statement to another's identical row type.
func sameRows[S, T any](in []S, conv func(S) T) []T { // arch-test:bare-any-generic — a row-type conversion of sqlc's identical rows.
	out := make([]T, 0, len(in))
	for _, x := range in {
		out = append(out, conv(x))
	}
	return out
}

func creditApplicationRow(x db.ListCreditApplicationsByPartyRow) query.CreditApplicationRow {
	return query.CreditApplicationRow{ID: idStr(x.ID), PartyID: idStr(x.PartyID), SourceKind: creditapplication.SourceKind(x.SourceKind),
		SourceID: idStr(x.SourceID), SourceSeq: x.SourceSeq, SourceRef: x.SourceRef, TargetKind: creditapplication.TargetKind(x.TargetKind),
		TargetID: idStr(x.TargetID), TargetRef: x.TargetRef, AmountPaise: x.AmountPaise, AppliedOn: pgconv.TimeFromPgDate(x.AppliedOn),
		ReversesID: optionalID(x.ReversesID), ReversedByID: optionalID(x.ReversedByID), Reason: x.Reason, CreatedAt: pgconv.TimeFromPg(x.CreatedAt),
		Author: creditapplication.Author{MembershipID: membership.ID(optionalID(x.CreatedByMembershipID)), OperatorPersonID: optionalID(x.OperatorPersonID)}}
}

// SupplierCredits reads a supplier's credits still to apply, through the partial indexes of the live credits.
func (r CreditReader) SupplierCredits(ctx context.Context, tenantID tenant.ID, supplierID string) ([]query.SupplierCredit, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	sid, err := parseID("supplier id", supplierID)
	if err != nil {
		return nil, err
	}
	var out []query.SupplierCredit
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListSupplierCredits(ctx, db.ListSupplierCreditsParams{TenantID: tid, SupplierID: pgconv.PgUUID(sid)})
		out = make([]query.SupplierCredit, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.SupplierCredit{SourceKind: creditapplication.SourceKind(x.SourceKind), SourceID: idStr(x.SourceID), NumberSeq: x.NumberSeq,
				Number: x.Number, Date: pgconv.TimeFromPgDate(x.DocOn), CreatedAt: pgconv.TimeFromPg(x.CreatedAt), AvailablePaise: x.AvailablePaise})
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: supplier credits: %w", err)
	}
	return out, nil
}
