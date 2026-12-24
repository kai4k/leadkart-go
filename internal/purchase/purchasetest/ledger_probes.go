// Package purchasetest holds Purchase probes and fixtures for tests in other packages.
//
// Every function goes through a shipped [db.Queries] method inside the tenant-scoped transaction
// the caller holds ([pg.Transactor.WithinTxPgxTenant]), so a test never writes SQL.
package purchasetest

import (
	"context"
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

// The newest-first keyset starts past every row: a cursor in the far future.
func farFuture() pgtype.Timestamptz { return pgconv.PgRequiredTimestamp(time.Now().AddDate(100, 0, 0)) }

func maxUUID() pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, Valid: true}
}
