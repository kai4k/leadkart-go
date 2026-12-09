package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// SourceKeyLedger is the source-key ledger over imports.source_keys (ADR 0081). Every method joins
// the tenant transaction on ctx (a chunk's), else opens a tenant transaction of its own; row-level
// security and an explicit tenant predicate both confine it to the company.
type SourceKeyLedger struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewSourceKeyLedger wires the ledger.
func NewSourceKeyLedger(pool *pgxpool.Pool, tx *pg.Transactor) *SourceKeyLedger {
	return &SourceKeyLedger{tx: tx, q: db.New(pool)}
}

var _ sourcekey.Ledger = (*SourceKeyLedger)(nil)

// runInTx joins the tenant transaction on ctx (refused when it is another company's or not a
// tenant transaction), else runs fn in a fresh tenant transaction.
func (l *SourceKeyLedger) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	return l.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, l.q.WithTx(tx))
	})
}

// AddAll satisfies [sourcekey.Ledger]: one INSERT ... SELECT FROM unnest, ON CONFLICT DO NOTHING; a
// row count short of the keys is [sourcekey.ErrTaken] (the caller's transaction rolls back, so the
// keys that were written go with it).
func (l *SourceKeyLedger) AddAll(ctx context.Context, tenantID tenant.ID, keys []sourcekey.Key) error {
	if len(keys) == 0 {
		return nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	p := db.InsertSourceKeysParams{TenantID: tid}
	for _, k := range keys {
		rid, err := pgconv.ParseUUID("record id", k.RecordID())
		if err != nil {
			return err
		}
		iid, err := pgconv.ParseUUID("import id", k.ImportID())
		if err != nil {
			return err
		}
		member, operator, err := actorColumns(k.Actor())
		if err != nil {
			return err
		}
		p.Kinds = append(p.Kinds, k.Kind())
		p.SourceKeys = append(p.SourceKeys, k.SourceKey())
		p.RecordIds = append(p.RecordIds, rid)
		p.ImportIds = append(p.ImportIds, iid)
		p.CreatedAts = append(p.CreatedAts, pgconv.PgRequiredTimestamp(k.CreatedAt()))
		p.MembershipIds = append(p.MembershipIds, member)
		p.OperatorPersonIds = append(p.OperatorPersonIds, operator)
	}
	var n int64
	err = l.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		var qerr error
		n, qerr = q.InsertSourceKeys(ctx, p)
		return qerr
	})
	if err != nil {
		return fmt.Errorf("source keys: add: %w", err)
	}
	if n != int64(len(keys)) {
		return fmt.Errorf("source keys: %d of %d already claimed: %w", int64(len(keys))-n, len(keys), sourcekey.ErrTaken)
	}
	return nil
}

// GetByKeys satisfies [sourcekey.Ledger].
func (l *SourceKeyLedger) GetByKeys(ctx context.Context, tenantID tenant.ID, kind string, keys []string) ([]sourcekey.Key, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	var out []sourcekey.Key
	err = l.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, qerr := q.GetSourceKeys(ctx, db.GetSourceKeysParams{TenantID: tid, Kind: kind, SourceKeys: keys})
		if qerr != nil {
			return qerr
		}
		out = make([]sourcekey.Key, 0, len(rows))
		for _, r := range rows {
			out = append(out, sourcekey.UnmarshalFromDB(tenant.ID(pgconv.UUIDFromPg(r.TenantID).String()), r.Kind,
				r.SourceKey, uuidString(r.RecordID), uuidString(r.ImportID),
				actorOf(r.CreatedByMembershipID, r.OperatorPersonID), pgconv.TimeFromPg(r.CreatedAt)))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("source keys: get: %w", err)
	}
	return out, nil
}

// uuidString is p as a UUID string; "" when NULL.
func uuidString(p pgtype.UUID) string {
	if !p.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(p).String()
}

// actorOf is the author stored as a membership or an operator person (zero when NULL).
func actorOf(membershipID, operatorPersonID pgtype.UUID) importlog.Actor {
	var a importlog.Actor
	if membershipID.Valid {
		a.MembershipID = membership.ID(pgconv.UUIDFromPg(membershipID).String())
	}
	if operatorPersonID.Valid {
		a.OperatorPersonID = importlog.PersonID(pgconv.UUIDFromPg(operatorPersonID).String())
	}
	return a
}
