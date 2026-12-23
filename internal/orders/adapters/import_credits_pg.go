// import_credits_pg.go — the pgx/sqlc-backed [creditapplication.ImportReader]: what one import's openings owe now,
// for the preview and the confirm of "apply credit oldest first" (apply credit 3).

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// ImportCredits is the pgx/sqlc-backed [creditapplication.ImportReader]. Every statement filters tenant_id and the
// transaction binds the tenant GUC so RLS holds; it joins the caller's transaction (the money lock's) when there is one.
type ImportCredits struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewImportCredits wires the reader.
func NewImportCredits(pool *pgxpool.Pool, tx *pg.Transactor) *ImportCredits {
	return &ImportCredits{tx: tx, q: db.New(pool)}
}

var _ creditapplication.ImportReader = (*ImportCredits)(nil)

// ImportDocuments satisfies [creditapplication.ImportReader]: the import's credits and open bills of every party; an
// import with no opening in the company is [settlement.ErrImportNotFound].
func (r *ImportCredits) ImportDocuments(ctx context.Context, tid tenancy.ID, importID string) ([]settlement.ImportDocument, error) {
	tp, ip, err := tenantAndID(tid, importID)
	if err != nil {
		return nil, err
	}
	var out []settlement.ImportDocument
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := q.ImportCreditDocuments(ctx, db.ImportCreditDocumentsParams{TenantID: tp, ImportID: ip})
		if qerr != nil {
			return fmt.Errorf("orders import credits: read the import: %w", qerr)
		}
		if len(rows) == 0 {
			known, qerr := q.ImportHasOpenings(ctx, db.ImportHasOpeningsParams{TenantID: tp, ImportID: ip})
			if qerr != nil {
				return fmt.Errorf("orders import credits: is the import known: %w", qerr)
			}
			if !known {
				return settlement.ErrImportNotFound
			}
		}
		out = make([]settlement.ImportDocument, 0, len(rows))
		for _, x := range rows {
			out = append(out, importDocument(x.CustomerLeadID, x.DocumentID, x.Kind, x.Number, x.BillDate, x.DueOn, x.OutstandingPaise))
		}
		return nil
	})
	return out, err
}

// ImportPartyDocuments satisfies [creditapplication.ImportReader]: one customer's documents of the import.
func (r *ImportCredits) ImportPartyDocuments(ctx context.Context, tid tenancy.ID, importID, partyID string) ([]settlement.ImportDocument, error) {
	tp, ip, err := tenantAndID(tid, importID)
	if err != nil {
		return nil, err
	}
	pp, err := pgconv.ParseUUID("party id", partyID)
	if err != nil {
		return nil, err
	}
	var out []settlement.ImportDocument
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ImportPartyCreditDocuments(ctx, db.ImportPartyCreditDocumentsParams{TenantID: tp, CustomerLeadID: pp})
		if qerr != nil {
			return fmt.Errorf("orders import credits: read the customer's documents: %w", qerr)
		}
		out = make([]settlement.ImportDocument, 0, len(rows))
		for _, x := range rows {
			if x.ImportID == ip {
				out = append(out, importDocument(x.CustomerLeadID, x.DocumentID, x.Kind, x.Number, x.BillDate, x.DueOn, x.OutstandingPaise))
			}
		}
		return nil
	})
	return out, err
}

func importDocument(party, id pgtype.UUID, kind, number string, billDate, dueOn pgtype.Date, outstanding int64) settlement.ImportDocument {
	return settlement.ImportDocument{PartyID: optionalID(party), ID: optionalID(id), Number: number,
		MayTakeCredit: kind != string(openingreceivable.KindOnAccount), BillDate: pgconv.TimeFromPgDate(billDate),
		DueOn: pgconv.TimeFromPgDate(dueOn), OutstandingPaise: outstanding}
}
