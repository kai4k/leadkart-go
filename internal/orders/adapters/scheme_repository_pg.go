package adapters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

// SchemeRepository is the pgx/sqlc-backed [scheme.Repository] and [query.SchemeReadModel].
type SchemeRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewSchemeRepository wires the repository.
func NewSchemeRepository(pool *pgxpool.Pool, tx *pg.Transactor) *SchemeRepository {
	return &SchemeRepository{tx: tx, q: db.New(pool)}
}

var (
	_ scheme.Repository     = (*SchemeRepository)(nil)
	_ query.SchemeReadModel = (*SchemeRepository)(nil)
)

// Tenant-scoped twice (TxScopeTenant semantics): statements filter tenant_id and the transaction
// carries the tenant for RLS.
func (r *SchemeRepository) runInTx(ctx context.Context, tid tenancy.ID, fn func(context.Context, *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, r.q.WithTx(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx))
	})
}

// Add satisfies [scheme.Repository].
func (r *SchemeRepository) Add(ctx context.Context, s *scheme.Scheme) error {
	tp, ip, err := tenantAndID(s.TenantID(), s.ID().String())
	if err != nil {
		return err
	}
	t := s.Terms()
	product, err := pgconv.ParseUUID("product id", t.ProductID)
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("created by", s.CreatedBy().String())
	if err != nil {
		return err
	}
	return r.runInTx(ctx, s.TenantID(), func(ctx context.Context, q *db.Queries) error {
		if err := q.InsertScheme(ctx, db.InsertSchemeParams{
			ID: ip, TenantID: tp, Name: t.Name, ProductID: product, Sku: t.SKU, ProductName: t.ProductName,
			BuyQuantity: t.BuyQuantity, FreeQuantity: t.FreeQuantity, AppliesTo: t.AppliesTo,
			ValidFrom: pgconv.PgDate(t.ValidFrom), ValidTo: pgconv.PgDate(t.ValidTo), Status: s.Status(),
			Version: s.Version(), CreatedByMembershipID: by, CreatedAt: pgconv.PgRequiredTimestamp(s.CreatedAt()),
		}); err != nil {
			return fmt.Errorf("orders repo: insert scheme: %w", err)
		}
		return insertSchemeCustomers(ctx, q, tp, ip, 1, t.CustomerIDs)
	})
}

func insertSchemeCustomers(ctx context.Context, q *db.Queries, tid, id pgtype.UUID, version int32, customerIDs []string) error {
	if len(customerIDs) == 0 {
		return nil
	}
	ids := make([]pgtype.UUID, len(customerIDs))
	for i, c := range customerIDs {
		parsed, err := pgconv.ParseUUID("customer lead id", c)
		if err != nil {
			return err
		}
		ids[i] = parsed
	}
	if err := q.InsertSchemeCustomers(ctx, db.InsertSchemeCustomersParams{
		TenantID: tid, SchemeID: id, CustomersVersion: version, CustomerLeadIds: ids,
	}); err != nil {
		return fmt.Errorf("orders repo: insert scheme customers: %w", err)
	}
	return nil
}

// GetByID satisfies [scheme.Repository].
func (r *SchemeRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id scheme.ID) (*scheme.Scheme, error) {
	found, err := r.ListByIDs(ctx, tenantID, []scheme.ID{id})
	if err != nil {
		return nil, err
	}
	s, ok := found[id]
	if !ok {
		return nil, scheme.ErrNotFound
	}
	return s, nil
}

// ListByIDs satisfies [scheme.Repository].
func (r *SchemeRepository) ListByIDs(ctx context.Context, tenantID tenancy.ID, ids []scheme.ID) (map[scheme.ID]*scheme.Scheme, error) {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	wanted := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if parsed, perr := uuid.Parse(id.String()); perr == nil {
			wanted = append(wanted, pgconv.PgUUID(parsed))
		}
	}
	out := map[scheme.ID]*scheme.Scheme{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := q.ListSchemesByIDs(ctx, db.ListSchemesByIDsParams{TenantID: tp, Ids: wanted})
		if qerr != nil {
			return fmt.Errorf("orders repo: list schemes by id: %w", qerr)
		}
		customers, qerr := schemeCustomers(ctx, q, tp, wanted)
		if qerr != nil {
			return qerr
		}
		for _, row := range rows {
			s := schemeFromRow(tenantID, row, customers[row.ID])
			out[s.ID()] = s
		}
		return nil
	})
	return out, err
}

func schemeCustomers(ctx context.Context, q *db.Queries, tid pgtype.UUID, ids []pgtype.UUID) (map[pgtype.UUID][]string, error) {
	rows, err := q.ListSchemeCustomers(ctx, db.ListSchemeCustomersParams{TenantID: tid, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("orders repo: list scheme customers: %w", err)
	}
	out := map[pgtype.UUID][]string{}
	for _, row := range rows {
		out[row.SchemeID] = append(out[row.SchemeID], stringFromPgUUID(row.CustomerLeadID))
	}
	return out, nil
}

func schemeFromRow(tenantID tenancy.ID, row db.OrdersScheme, customerIDs []string) *scheme.Scheme {
	return scheme.UnmarshalFromDB(scheme.Snapshot{
		ID: scheme.ID(stringFromPgUUID(row.ID)), TenantID: tenantID,
		Terms: scheme.Terms{
			Name: row.Name, ProductID: stringFromPgUUID(row.ProductID), SKU: row.Sku, ProductName: row.ProductName,
			BuyQuantity: row.BuyQuantity, FreeQuantity: row.FreeQuantity, AppliesTo: row.AppliesTo,
			CustomerIDs: customerIDs, ValidFrom: pgconv.TimeFromPgDate(row.ValidFrom), ValidTo: pgconv.TimeFromPgDate(row.ValidTo),
		},
		Active: row.Status == scheme.StatusActive, Version: row.Version,
		CreatedBy: memberid.ID(stringFromPgUUID(row.CreatedByMembershipID)), CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		UpdatedBy: memberid.ID(stringFromPgUUID(row.UpdatedByMembershipID)), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	})
}

// UpdateByID satisfies [scheme.Repository]. A changed customer list is written as the next version of
// the list; the old one stays.
func (r *SchemeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id scheme.ID, mutator func(*scheme.Scheme) (bool, error)) error {
	tp, ip, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetSchemeForUpdate(ctx, db.GetSchemeForUpdateParams{TenantID: tp, ID: ip})
		if errors.Is(err, pgx.ErrNoRows) {
			return scheme.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orders repo: lock scheme: %w", err)
		}
		customers, err := schemeCustomers(ctx, q, tp, []pgtype.UUID{ip})
		if err != nil {
			return err
		}
		s := schemeFromRow(tenantID, row, customers[row.ID])
		before := s.Terms().CustomerIDs
		persist, err := mutator(s)
		if err != nil || !persist {
			return err
		}
		t := s.Terms()
		version := row.CustomersVersion
		if !slices.Equal(before, t.CustomerIDs) {
			version++
			if err := insertSchemeCustomers(ctx, q, tp, ip, version, t.CustomerIDs); err != nil {
				return err
			}
		}
		if err := q.UpdateScheme(ctx, db.UpdateSchemeParams{
			TenantID: tp, ID: ip, Name: t.Name, AppliesTo: t.AppliesTo, ValidTo: pgconv.PgDate(t.ValidTo),
			Status: s.Status(), Version: s.Version(), CustomersVersion: version,
			UpdatedByMembershipID: pgUUIDFromStringOrNull(s.UpdatedBy().String()), UpdatedAt: pgconv.PgTimestamp(s.UpdatedAt()),
		}); err != nil {
			return fmt.Errorf("orders repo: update scheme: %w", err)
		}
		return nil
	})
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ListSchemes satisfies [query.SchemeReadModel].
func (r *SchemeRepository) ListSchemes(ctx context.Context, tenantID tenancy.ID, f query.SchemeFilter, after pagination.Cursor, limit int) ([]query.SchemeSummary, error) {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	params := db.ListSchemesPageParams{
		TenantID: tp, ProductID: pgUUIDFromStringOrNull(f.ProductID), CustomerLeadID: pgUUIDFromStringOrNull(f.CustomerID),
		NamePrefix: likeEscaper.Replace(strings.ToLower(f.Search)), Status: f.Status, Today: pgconv.PgDate(f.Today),
		CursorCreatedAt: pgconv.PgTimestampAfterAll(), CursorID: pgconv.PgUUID(uuid.Max),
		RowLimit: int32(limit), //nolint:gosec // a page size
	}
	if after.ID != "" {
		id, err := uuid.Parse(after.ID)
		if err != nil {
			return nil, fmt.Errorf("orders repo: parse cursor id: %w", err)
		}
		params.CursorCreatedAt, params.CursorID = pgconv.PgRequiredTimestamp(after.SortValue), pgconv.PgUUID(id)
	}
	var out []query.SchemeSummary
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListSchemesPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("orders repo: list schemes: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.SchemeSummary{
				Scheme:        schemeFromRow(tenantID, row.OrdersScheme, nil),
				CustomerCount: int(row.CustomerCount),
			})
		}
		return nil
	})
	return out, err
}

// ListApplicableSchemes satisfies [query.SchemeReadModel]. The schemes come without their customer lists.
func (r *SchemeRepository) ListApplicableSchemes(ctx context.Context, tenantID tenancy.ID, customerID string, productIDs []string, on time.Time) ([]*scheme.Scheme, error) {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	products := make([]pgtype.UUID, 0, len(productIDs))
	for _, p := range productIDs {
		if parsed, perr := uuid.Parse(p); perr == nil {
			products = append(products, pgconv.PgUUID(parsed))
		}
	}
	var out []*scheme.Scheme
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListApplicableSchemes(ctx, db.ListApplicableSchemesParams{
			TenantID: tp, ProductIds: products, CustomerLeadID: pgUUIDFromStringOrNull(customerID), OnDay: pgconv.PgDate(on),
		})
		if qerr != nil {
			return fmt.Errorf("orders repo: list applicable schemes: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, schemeFromRow(tenantID, row, nil))
		}
		return nil
	})
	return out, err
}
