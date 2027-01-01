package adapters

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// Reader is the base of the Purchase read side: it runs a read on a tenant-scoped transaction,
// joining the caller's when ctx carries one (a read that always began its own would take a second
// connection inside a caller's transaction, the trap ADR 0072 named, kept by ADR 0086, Decision 9). Each reader family below embeds
// it and carries its own list methods (the lists share a name, so each family is its own type).
type Reader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReader wires the base reader.
func NewReader(pool *pgxpool.Pool, tx *pg.Transactor) *Reader {
	return &Reader{tx: tx, q: db.New(pool)}
}

var (
	_ query.SupplierNamer = (*Reader)(nil)
)

// read runs fn on a tenant-scoped transaction (joining the caller's).
func (r *Reader) read(ctx context.Context, tenantID tenancy.ID, fn func(q *db.Queries) error) error {
	return r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(_ context.Context, tx pgx.Tx) error {
		return fn(r.q.WithTx(tx))
	})
}

// readList runs a list read (a page of documents, the payables, the ITC-04 export) like [Reader.read], planned
// with its real values: the transaction sets plan_cache_mode = force_custom_plan, as the orders lists do
// ([pg.Transactor.JoinTxPgxTenantCustomPlans]). Each list reads its page through an index keyed by its filter,
// then its page order; only a plan that sees the company, the supplier or the state knows whether that set
// spans many pages (walk the index to the page) or is smaller than one (read it whole and sort it). A
// generic plan prices every company at a few rows beside the long tail of small ones, and then a bitmap read
// of the company's history and a sort costs a hair under the walk (lane PL). Pinned by
// TestPurchaseListReaders_PlanCustom; the plan gates plan the custom plan, the one these reads run.
func (r *Reader) readList(ctx context.Context, tenantID tenancy.ID, fn func(q *db.Queries) error) error {
	return r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(_ context.Context, tx pgx.Tx) error {
		return fn(r.q.WithTx(tx))
	})
}

// readListSnapshot is [Reader.readList] for a page read in several statements (a walk of keys, then the rows of the page): without a
// caller's transaction it is one REPEATABLE READ, read-only transaction ([pg.Transactor.JoinTxPgxTenantSnapshot], custom plans too), so a
// row changed between the statements is shown as the walk saw it, never as a row that no longer matches its own filter.
func (r *Reader) readListSnapshot(ctx context.Context, tenantID tenancy.ID, fn func(q *db.Queries) error) error {
	return r.tx.JoinTxPgxTenantSnapshot(ctx, tenancy.ID(tenantID), func(_ context.Context, tx pgx.Tx) error {
		return fn(r.q.WithTx(tx))
	})
}

// firstPageID is the id bound of a first page read newest first.
var firstPageID = pgconv.PgUUID(uuid.Max)

// keysetDesc turns a page position into the bound of a created-at-descending keyset.
func keysetDesc(p query.Page) (pgtype.Timestamptz, pgtype.UUID, error) {
	if p.Cursor.ID == "" {
		return pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue()), firstPageID, nil
	}
	id, err := uuid.Parse(p.Cursor.ID)
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, fmt.Errorf("purchase reader: cursor id: %w", err)
	}
	return pgconv.PgRequiredTimestamp(p.Cursor.SortValue), pgconv.PgUUID(id), nil
}

// limit is the row limit of a keyset page: one more than the page, to see whether there is a next.
func limit(p query.Page) int32 {
	return int32(p.PageSize + 1) //nolint:gosec // page size clamped to MaxPageSize (200)
}

// businessDayOffset is the company's business-day offset (company.BusinessDayOffsetMinutes) as a statement takes it,
// so a date SQL computes is the date company.BusinessDay gives in Go: the one rule, never a zone of SQL's own.
func businessDayOffset() int32 {
	return int32(company.BusinessDayOffsetMinutes()) //nolint:gosec // a civil offset, within expiry.MinOffsetMinutes..MaxOffsetMinutes
}

// optUUID maps an optional id filter ("" = none) to the driver's nullable uuid.
func optUUID(s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("purchase reader: filter id: %w", err)
	}
	return pgconv.PgUUID(id), nil
}

func tenantUUID(tenantID tenancy.ID) (pgtype.UUID, error) {
	id, err := parseID("tenant id", tenantID.String())
	return pgconv.PgUUID(id), err
}

func idStr(u pgtype.UUID) string { return pgconv.UUIDFromPg(u).String() }

// pageOf builds the wire page of a result fetched with limit(p) rows; an empty page has an empty list, never null.
func pageOf[T any](rows []T, p query.Page, bind pagination.Binding, cur func(T) pagination.Cursor) (pagination.Page[T], error) { // arch-test:bare-any-generic — pure container builder.
	out, err := pagination.BuildPage(rows, p.PageSize, bind, cur)
	if err != nil {
		return pagination.Page[T]{}, err
	}
	if out.Items == nil {
		out.Items = []T{}
	}
	return out, nil
}

// readKeyset is the shared shape of a created-at keyset list (list is its key, which binds the cursors it mints): bind the tenant and the cursor, fetch
// one page on the caller's transaction, build the page.
func readKeyset[T any](ctx context.Context, r *Reader, tenantID tenancy.ID, bound pagination.Binding, p query.Page, // arch-test:bare-any-generic — a row container.
	fetch func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]T, error), cur func(T) pagination.Cursor) (pagination.Page[T], error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return pagination.Page[T]{}, err
	}
	at, id, err := keysetDesc(p)
	if err != nil {
		return pagination.Page[T]{}, err
	}
	var rows []T
	err = r.readList(ctx, tenantID, func(q *db.Queries) error {
		var ferr error
		rows, ferr = fetch(q, tid, at, id)
		return ferr
	})
	if err != nil {
		return pagination.Page[T]{}, fmt.Errorf("purchase reader: list: %w", err)
	}
	return pageOf(rows, p, bound, cur)
}

// SupplierIDsByName satisfies [query.SupplierSearcher]: the suppliers whose name starts with prefix,
// case-insensitively, at most limit of them (one index range, behind row-level security).
func (r *Reader) SupplierIDsByName(ctx context.Context, tenantID tenancy.ID, prefix string, limit int) ([]string, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	var out []string
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		ids, qerr := q.SearchSupplierIDsByName(ctx, db.SearchSupplierIDsByNameParams{TenantID: tid, NamePrefix: prefix, RowLimit: int32(min(limit, 10_000))}) //nolint:gosec // bounded above
		for _, id := range ids {
			out = append(out, idStr(id))
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: supplier search: %w", err)
	}
	return out, nil
}

// idsByRef reads the ids of a search by the supplier's number; number 0 names no document of its own.
func (r *Reader) idsByRef(ctx context.Context, tenantID tenancy.ID, number int64,
	find func(q *db.Queries, tid pgtype.UUID, own *int64) ([]pgtype.UUID, error)) ([]string, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	var own *int64
	if number > 0 {
		own = &number
	}
	var out []string
	err = r.readList(ctx, tenantID, func(q *db.Queries) error {
		ids, qerr := find(q, tid, own)
		for _, id := range ids {
			out = append(out, idStr(id))
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: number search: %w", err)
	}
	return out, nil
}

// searchParams maps a resolved search to the list statements' three search parameters.
func searchParams(s query.Search) (restrict bool, ids []pgtype.UUID, number *int64, err error) {
	if s.Number > 0 {
		n := s.Number
		number = &n
	}
	if !s.Restricted {
		return false, []pgtype.UUID{}, number, nil
	}
	ids, err = parseUUIDs(s.SupplierIDs)
	return true, ids, number, err
}

// parseUUIDs reads the ids a search named.
func parseUUIDs(in []string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(in))
	for _, id := range in {
		u, err := uuid.Parse(id)
		if err != nil {
			return nil, fmt.Errorf("purchase reader: search id: %w", err)
		}
		out = append(out, pgconv.PgUUID(u))
	}
	return out, nil
}

// listScope is what one document list read binds for its supplier filter and its search (lane PL):
//   - suppliers: the supplier filter, or the suppliers a search named, for the list's OfSuppliers statement,
//     which walks each one's index a LIMIT 1 seek at a time (fix round 1, C-1: never a supplier's history);
//   - number: the search by number, a key probe of the list's own statement; numberOf keeps its document
//     only when it is that supplier's (a number searched inside one supplier's list);
//   - neither: the company's page, the list's own statement;
//   - empty: no document can match (a search that named no supplier, or none that the filter keeps);
//   - documents: the documents a search by the supplier's number named; supplier then narrows them.
//
// A search is a number, documents or suppliers, never two of them ([query.Search]).
type listScope struct {
	suppliers []pgtype.UUID
	number    *int64
	numberOf  pgtype.UUID
	documents []pgtype.UUID
	supplier  pgtype.UUID
	empty     bool
}

// scopeOf resolves a list's supplier filter ("" = none) and its search into a [listScope].
func scopeOf(supplierFilter string, s query.Search) (listScope, error) {
	sid, err := optUUID(supplierFilter)
	if err != nil {
		return listScope{}, err
	}
	if len(s.DocumentIDs) > 0 {
		docs, err := parseUUIDs(s.DocumentIDs)
		return listScope{documents: docs, supplier: sid}, err
	}
	restrict, ids, number, err := searchParams(s)
	if err != nil {
		return listScope{}, err
	}
	sc := listScope{number: number}
	switch {
	case number != nil:
		sc.numberOf = sid
	case !restrict:
		if sid.Valid {
			sc.suppliers = []pgtype.UUID{sid}
		}
	case sid.Valid:
		// a search inside one supplier's list: that supplier, if the search named it
		sc.empty = !slices.Contains(ids, sid)
		sc.suppliers = []pgtype.UUID{sid}
	case len(ids) == 0:
		sc.empty = true
	default:
		sc.suppliers = ids
	}
	return sc, nil
}

// ofSupplier keeps the rows of supplier, every row when it is not set: a number probe inside one supplier's
// list (at most one row).
func ofSupplier[T any](rows []T, supplier pgtype.UUID, of func(T) pgtype.UUID) []T { // arch-test:bare-any-generic — a row filter.
	if !supplier.Valid {
		return rows
	}
	return slices.DeleteFunc(rows, func(x T) bool { return of(x) != supplier })
}

// SupplierNames answers the display names of the given suppliers.
func (r *Reader) SupplierNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error) {
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, s := range ids {
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("purchase reader: supplier id: %w", err)
		}
		uids = append(uids, pgconv.PgUUID(u))
	}
	out := make(map[string]string, len(ids))
	err := r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.SupplierNames(ctx, uids)
		for _, x := range rows {
			out[idStr(x.ID)] = x.Name
		}
		return qerr
	})
	return out, err
}

var _ query.SupplierFactsReader = (*Reader)(nil)

// SupplierFactsByIDs answers the facts of the company's suppliers among ids (an id not of the
// company is not answered).
func (r *Reader) SupplierFactsByIDs(ctx context.Context, tenantID tenancy.ID, ids []string) ([]query.SupplierFact, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("purchase reader: tenant id: %w", err)
	}
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, s := range ids {
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("purchase reader: supplier id: %w", err)
		}
		uids = append(uids, pgconv.PgUUID(u))
	}
	var out []query.SupplierFact
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListSupplierFactsByIDs(ctx, db.ListSupplierFactsByIDsParams{TenantID: pgconv.PgUUID(tid), Ids: uids})
		for _, x := range rows {
			out = append(out, query.SupplierFact{ID: idStr(x.ID), Name: x.Name, MfgLicence: x.MfgLicence})
		}
		return qerr
	})
	return out, err
}

// SupplierFactsByNames answers, per name asked, every supplier of the company whose name equals it
// as the list compares names (trimmed, case ignored).
func (r *Reader) SupplierFactsByNames(ctx context.Context, tenantID tenancy.ID, names []string) (map[string][]query.SupplierFact, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("purchase reader: tenant id: %w", err)
	}
	out := map[string][]query.SupplierFact{}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListSupplierFactsByNames(ctx, db.ListSupplierFactsByNamesParams{TenantID: pgconv.PgUUID(tid), Names: names})
		for _, x := range rows {
			out[x.Asked] = append(out[x.Asked], query.SupplierFact{ID: idStr(x.ID), Name: x.Name, MfgLicence: x.MfgLicence})
		}
		return qerr
	})
	return out, err
}

// ----- suppliers ---------------------------------------------------------------------

// SupplierReader is the [query.SupplierReader] of the module.
type SupplierReader struct{ *Reader }

var _ query.SupplierReader = SupplierReader{}

// ListPage lists suppliers, newest first.
func (r SupplierReader) ListPage(ctx context.Context, tenantID tenancy.ID, f query.SupplierFilter, p query.Page) (pagination.Page[query.SupplierRow], error) {
	restrict, ids, _, err := searchParams(p.Search)
	if err != nil {
		return pagination.Page[query.SupplierRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, f.Filtered(pagination.BindTenant(pagination.ListPurchaseSuppliers, tenantID), p.Q), p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.SupplierRow, error) {
		rows, err := q.ListSuppliersPage(ctx, db.ListSuppliersPageParams{TenantID: tid, ActiveFilter: f.Active, Kind: f.Kind, Missing: f.Missing,
			RestrictIds: restrict, Ids: ids, CursorCreatedAt: at, CursorID: id, RowLimit: limit(p)})
		out := make([]query.SupplierRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.SupplierRow{ID: idStr(x.ID), Name: x.Name, Kind: x.Kind, GSTIN: derefText(x.Gstin), StateCode: x.StateCode,
				Phone: x.Phone, PaymentTermsDays: int(x.PaymentTermsDays), MSMECategory: x.MsmeCategory, Active: x.IsActive, CreatedAt: pgconv.TimeFromPg(x.CreatedAt),
				MissingFields: completeness.Fields(supplier.Presence{Kind: supplier.Kind(x.Kind), StateCode: x.StateCode, DrugLicence: x.DrugLicence, MfgLicence: x.MfgLicence}.MissingFields())})
		}
		return out, err
	}, func(x query.SupplierRow) pagination.Cursor {
		return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID}
	})
}

// Options lists the supplier picker entries.
func (r SupplierReader) Options(ctx context.Context, tenantID tenancy.ID, prefix string, n int) ([]query.SupplierOption, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	var out []query.SupplierOption
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListSupplierOptions(ctx, db.ListSupplierOptionsParams{TenantID: tid, NamePrefix: prefix, RowLimit: int32(n)}) //nolint:gosec // bounded by query.OptionsLimit
		for _, x := range rows {
			out = append(out, query.SupplierOption{ID: idStr(x.ID), Name: x.Name, Kind: x.Kind, StateCode: x.StateCode, Active: x.IsActive})
		}
		return qerr
	})
	return out, err
}

// Balance reads what the company owes a supplier and the advances paid to it.
func (r SupplierReader) Balance(ctx context.Context, tenantID tenancy.ID, supplierID string) (outstanding, onAccount int64, err error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return 0, 0, err
	}
	sid, err := optUUID(supplierID)
	if err != nil {
		return 0, 0, err
	}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		row, qerr := q.SupplierBalance(ctx, db.SupplierBalanceParams{TenantID: tid, SupplierID: sid})
		outstanding, onAccount = row.OutstandingPaise, row.OnAccountPaise
		return qerr
	})
	return outstanding, onAccount, err
}

// ----- materials ---------------------------------------------------------------------

// MaterialReader is the [query.MaterialReader] of the module.
type MaterialReader struct{ *Reader }

var _ query.MaterialReader = MaterialReader{}

// ListPage lists packing materials, newest first.
func (r MaterialReader) ListPage(ctx context.Context, tenantID tenancy.ID, active string, p query.Page) (pagination.Page[query.MaterialRow], error) {
	return readKeyset(ctx, r.Reader, tenantID, query.MaterialsFiltered(pagination.BindTenant(pagination.ListPurchaseMaterials, tenantID), active), p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.MaterialRow, error) {
		rows, err := q.ListMaterialsPage(ctx, db.ListMaterialsPageParams{TenantID: tid, ActiveFilter: active, CursorCreatedAt: at, CursorID: id, RowLimit: limit(p)})
		out := make([]query.MaterialRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.MaterialRow{ID: idStr(x.ID), Name: x.Name, Unit: x.Unit, HSN: x.Hsn, GSTRateBps: int(x.GstRateBps),
				ReorderLevel: x.ReorderLevel, OnHand: x.QuantityOnHand, Active: x.IsActive, CreatedAt: pgconv.TimeFromPg(x.CreatedAt)})
		}
		return out, err
	}, func(x query.MaterialRow) pagination.Cursor {
		return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID}
	})
}

// Options lists the packing-material picker entries.
func (r MaterialReader) Options(ctx context.Context, tenantID tenancy.ID, prefix string, n int) ([]query.MaterialOption, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	var out []query.MaterialOption
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListMaterialOptions(ctx, db.ListMaterialOptionsParams{TenantID: tid, NamePrefix: material.NameKey(prefix), RowLimit: int32(n)}) //nolint:gosec // bounded by query.OptionsLimit
		for _, x := range rows {
			out = append(out, query.MaterialOption{ID: idStr(x.ID), Name: x.Name, Unit: x.Unit, HSN: x.Hsn, GSTRateBps: int(x.GstRateBps),
				OnHand: x.QuantityOnHand, Active: x.IsActive})
		}
		return qerr
	})
	return out, err
}

// Movements lists one material's ledger, newest first.
func (r MaterialReader) Movements(ctx context.Context, tenantID tenancy.ID, materialID string, p query.Page) (pagination.Page[query.MovementRow], error) {
	mid, err := optUUID(materialID)
	if err != nil {
		return pagination.Page[query.MovementRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, query.MovementsFiltered(pagination.BindTenant(pagination.ListPurchaseMaterialMoves, tenantID), materialID), p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.MovementRow, error) {
		rows, qerr := q.ListMaterialMovementsPage(ctx, db.ListMaterialMovementsPageParams{TenantID: tid, MaterialID: mid, CursorAt: at, CursorID: id, RowLimit: limit(p)})
		out := make([]query.MovementRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.MovementRow{ID: idStr(x.ID), Kind: x.Kind, Quantity: x.Quantity, OnHandAfter: x.OnHandAfter,
				Reference: x.Reference, OccurredAt: pgconv.TimeFromPg(x.OccurredAt)})
		}
		return out, qerr
	}, func(x query.MovementRow) pagination.Cursor {
		return pagination.Cursor{SortValue: x.OccurredAt, ID: x.ID}
	})
}

// SupplierFactsByKeys answers the facts of the company's suppliers that carry one of keys as the key an
// import landed them under, keyed by that key (a key no supplier of the company carries is absent).
func (r *Reader) SupplierFactsByKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]query.SupplierFact, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("purchase reader: tenant id: %w", err)
	}
	out := map[string]query.SupplierFact{}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListSupplierFactsBySourceKeys(ctx, db.ListSupplierFactsBySourceKeysParams{TenantID: pgconv.PgUUID(tid), SourceKeys: keys})
		for _, x := range rows {
			out[x.SourceKey] = query.SupplierFact{ID: idStr(x.ID), Name: x.Name, MfgLicence: x.MfgLicence}
		}
		return qerr
	})
	return out, err
}

// convertRows maps one statement's rows to another's of the same shape (a list's OfSuppliers statement
// answers the columns of the list's own).
func convertRows[F, T any](in []F, conv func(F) T) []T { // arch-test:bare-any-generic — a row mapper.
	out := make([]T, 0, len(in))
	for _, x := range in {
		out = append(out, conv(x))
	}
	return out
}
