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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
func InsertOpeningPayables(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, importID, memberID string, rows []OpeningRow) error {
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

// OutstandingOf sums the outstanding paise of the opening payables.
func OutstandingOf(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, openingIDs []string) (int64, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return 0, err
	}
	q := db.New(tx)
	var sum int64
	for _, s := range openingIDs {
		id, err := pgconv.ParseUUID("opening id", s)
		if err != nil {
			return 0, err
		}
		o, err := q.GetOpeningPayable(ctx, db.GetOpeningPayableParams{TenantID: tid, ID: id})
		if err != nil {
			return 0, fmt.Errorf("read opening payable %s: %w", s, err)
		}
		sum += o.OutstandingPaise
	}
	return sum, nil
}

// ApplicationAuthors is who wrote each of a supplier's credit applications.
type ApplicationAuthors struct{ CreatedBy, OperatorPerson string }

// CreditApplicationAuthors lists the authors of every credit application of one supplier ("" for the
// author that is not set).
func CreditApplicationAuthors(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, supplierID string) ([]ApplicationAuthors, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return nil, err
	}
	party, err := pgconv.ParseUUID("supplier id", supplierID)
	if err != nil {
		return nil, err
	}
	rows, err := db.New(tx).ListCreditApplicationsByParty(ctx, db.ListCreditApplicationsByPartyParams{
		TenantID: tid, PartyID: party, CursorCreatedAt: farFuture(), CursorID: maxUUID(), RowLimit: 100000,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ApplicationAuthors, len(rows))
	for i, r := range rows {
		if r.CreatedByMembershipID.Valid {
			out[i].CreatedBy = pgconv.UUIDFromPg(r.CreatedByMembershipID).String()
		}
		if r.OperatorPersonID.Valid {
			out[i].OperatorPerson = pgconv.UUIDFromPg(r.OperatorPersonID).String()
		}
	}
	return out, nil
}

// The newest-first keyset starts past every row: a cursor in the far future.
func farFuture() pgtype.Timestamptz { return pgconv.PgRequiredTimestamp(time.Now().AddDate(100, 0, 0)) }

func maxUUID() pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, Valid: true}
}

// CreditRowsOfSource counts a source's applications and reversals.
func CreditRowsOfSource(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, sourceID string) (applications, reversals int, err error) {
	rows, err := listBySource(ctx, tx, tenantID, sourceID)
	if err != nil {
		return 0, 0, err
	}
	for _, r := range rows {
		if r.ReversesID.Valid {
			reversals++
		} else {
			applications++
		}
	}
	return applications, reversals, nil
}

// LiveApplicationOf is the id of the one application of source to target that no reversal undoes.
func LiveApplicationOf(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, sourceID, targetID string) (string, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return "", err
	}
	src, err := pgconv.ParseUUID("source id", sourceID)
	if err != nil {
		return "", err
	}
	tgt, err := pgconv.ParseUUID("target id", targetID)
	if err != nil {
		return "", err
	}
	rows, err := db.New(tx).ListLiveCreditApplicationsBySource(ctx, db.ListLiveCreditApplicationsBySourceParams{TenantID: tid, SourceID: src})
	if err != nil {
		return "", err
	}
	var found []string
	for _, r := range rows {
		if r.TargetID == tgt {
			found = append(found, pgconv.UUIDFromPg(r.ID).String())
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%d live applications of %s to %s; want one", len(found), sourceID, targetID)
	}
	return found[0], nil
}

func listBySource(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, sourceID string) ([]db.ListCreditApplicationsBySourceRow, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return nil, err
	}
	src, err := pgconv.ParseUUID("source id", sourceID)
	if err != nil {
		return nil, err
	}
	return db.New(tx).ListCreditApplicationsBySource(ctx, db.ListCreditApplicationsBySourceParams{
		TenantID: tid, SourceID: src, CursorCreatedAt: farFuture(), CursorID: maxUUID(), RowLimit: 100000,
	})
}
