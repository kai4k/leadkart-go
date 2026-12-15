// target_parties_pg.go — [command.TargetPartyReader]: the suppliers of a credit write's targets in one read, before
// any of them is locked (the supplier money lock's R2).

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// TargetPartyReader is the pgx/sqlc-backed [command.TargetPartyReader].
type TargetPartyReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewTargetPartyReader wires the reader.
func NewTargetPartyReader(pool *pgxpool.Pool, tx *pg.Transactor) *TargetPartyReader {
	return &TargetPartyReader{tx: tx, q: db.New(pool)}
}

var _ command.TargetPartyReader = (*TargetPartyReader)(nil)

// TargetParties satisfies [command.TargetPartyReader]: one statement (ListTargetSuppliers) in the transaction on ctx,
// or a tenant read of its own. An id that is no uuid names nothing, so it is absent.
func (r *TargetPartyReader) TargetParties(ctx context.Context, tid tenant.ID, billIDs, openingIDs []string) (map[string]string, map[string]string, error) {
	bills, openings := map[string]string{}, map[string]string{}
	billKeys, billNamed := targetKeys(billIDs)
	openingKeys, openingNamed := targetKeys(openingIDs)
	if len(billKeys) == 0 && len(openingKeys) == 0 {
		return bills, openings, nil
	}
	tenantID, err := pgconv.ParseUUID("tenant id", tid.String())
	if err != nil {
		return nil, nil, err
	}
	err = runInTx(ctx, r.tx, tid, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListTargetSuppliers(ctx, db.ListTargetSuppliersParams{TenantID: tenantID, BillIds: billKeys, OpeningIds: openingKeys})
		if qerr != nil {
			return fmt.Errorf("purchase adapters: read the targets' suppliers: %w", qerr)
		}
		for _, row := range rows {
			out, named := bills, billNamed
			if row.TargetKind == "opening" {
				out, named = openings, openingNamed
			}
			supplierID := pgconv.UUIDFromPg(row.SupplierID).String()
			for _, id := range named[pgconv.UUIDFromPg(row.ID).String()] {
				out[id] = supplierID
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return bills, openings, nil
}

// targetKeys parses ids: the distinct keys to read, and the ids as named under each key's canonical text.
func targetKeys(ids []string) ([]pgtype.UUID, map[string][]string) {
	keys := make([]pgtype.UUID, 0, len(ids))
	named := make(map[string][]string, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		canonical := u.String()
		if _, seen := named[canonical]; !seen {
			keys = append(keys, pgconv.PgUUID(u))
		}
		named[canonical] = append(named[canonical], id)
	}
	return keys, named
}
