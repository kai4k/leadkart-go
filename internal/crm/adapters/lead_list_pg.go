// lead_list_pg.go — the lead list reads (ListSorted, GetListed) and the command-side ListPage. Tenant-scoped
// through [pg.TxScopeTenant]: the transaction binds app.tenant_id from the explicit tenant id (ADR 0062).
//
// The list is read as a walk under the LIST SCAN BUDGET (ADR 0089, PROGRAM.md): see lead_walk_pg.go for the plans, the path and the segments, and
// leadlistsgen for the statements.
package adapters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

//go:generate go run ./leadlistsgen/gen

// ErrViewNeedsDefaultSort is a handover batch list asked for a sort its statement does not serve (the port offers that view only its default,
// ListSpec.ViewSorts): a handler bug, never the client's.
var ErrViewNeedsDefaultSort = errors.New("crm lead list: the handover batch view serves only created:desc")

// leadListArgs is every parameter any lead list statement takes; its field names are the sqlc Params'
// (lead_list_args_gen.go copies them into each statement's own struct).
type leadListArgs struct {
	TenantID pgtype.UUID
	BatchID  pgtype.UUID
	PageSize int32
	RowCap   int32
	Missing  string

	OwnerRestricted bool
	OwnerMembers    []pgtype.UUID // any of; the unit of a walk names one
	OwnerPool       bool

	Stages, Temperatures                                                            []string
	SourceSet, WantPurchased, WantManual, WantImported                              bool
	Cities, Districts, States, Pincodes, BusinessTypes, MedicineSystems             []string
	ProductRanges, DosageForms, Tags                                                []string
	NamePrefix, PhoneExact, PhonePrefix, Gstin                                      *string
	CreatedFrom, CreatedTo, ConvertedFrom, ConvertedTo                              pgtype.Timestamptz
	LastContactedFrom, LastContactedTo, NotContactedSince, FollowUpFrom, FollowUpTo pgtype.Timestamptz
	NoFollowUp, HasPhone, HasGstFlag, HasDrugLicenceFlag                            bool

	// the walk: which index it seeks (the selector and the value that index pins), the scan budget it has and whether it judges anything the index
	// does not serve
	Walk                string
	WalkMember          pgtype.UUID
	WalkCity, WalkStage *string
	ScanBudget          int32
	HasResidual         bool

	CursorTime pgtype.Timestamptz
	CursorText string
	CursorNum  int64
	CursorID   pgtype.UUID
}

func newLeadListArgs(tenantID pgtype.UUID, f crmlead.ListFilter, limit int32) (leadListArgs, error) {
	a := leadListArgs{
		TenantID: tenantID, PageSize: limit, Missing: f.Missing,
		OwnerRestricted: f.Owner.Restricted, OwnerPool: f.Owner.Pool,
		Stages: stagesParam(f.Stages), Temperatures: temperaturesParam(f.Temperatures),
		Districts: nullableTextArray(f.Districts), States: nullableTextArray(f.States), Pincodes: nullableTextArray(f.Pincodes),
		BusinessTypes: nullableTextArray(f.BusinessTypes), MedicineSystems: nullableTextArray(f.MedicineSystems),
		ProductRanges: nullableTextArray(f.ProductRanges), DosageForms: nullableTextArray(f.DosageForms), Tags: nullableTextArray(crmlead.NormalizeTags(f.Tags)),
		NamePrefix: pgconv.ZeroToNil(strings.TrimSpace(f.NameQuery)), PhoneExact: pgconv.ZeroToNil(f.PhoneExact), PhonePrefix: pgconv.ZeroToNil(f.PhonePrefix),
		Gstin:       pgconv.ZeroToNil(strings.ToUpper(strings.TrimSpace(f.GSTIN))),
		CreatedFrom: pgconv.PgTimestampPtr(f.Created.From), CreatedTo: pgconv.PgTimestampPtr(f.Created.To),
		ConvertedFrom: pgconv.PgTimestampPtr(f.Converted.From), ConvertedTo: pgconv.PgTimestampPtr(f.Converted.To),
		LastContactedFrom: pgconv.PgTimestampPtr(f.LastContacted.From), LastContactedTo: pgconv.PgTimestampPtr(f.LastContacted.To),
		NotContactedSince: pgconv.PgTimestampPtr(f.NotContactedSince),
		FollowUpFrom:      pgconv.PgTimestampPtr(f.FollowUp.From), FollowUpTo: pgconv.PgTimestampPtr(f.FollowUp.To),
		NoFollowUp: f.NoFollowUp, HasPhone: f.HasPhone, HasGstFlag: f.HasGST, HasDrugLicenceFlag: f.HasDrugLicence,
	}
	for _, c := range f.Cities {
		a.Cities = append(a.Cities, crmlead.CityKey(c))
	}
	if len(f.Sources) > 0 {
		a.SourceSet = true
		for _, s := range f.Sources {
			switch s {
			case crmlead.SourcePurchased:
				a.WantPurchased = true
			case crmlead.SourceManual:
				a.WantManual = true
			case crmlead.SourceImported:
				a.WantImported = true
			}
		}
	}
	if f.Owner.Restricted {
		a.OwnerMembers = make([]pgtype.UUID, 0, len(f.Owner.Members))
		for _, m := range f.Owner.Members {
			id, err := uuid.Parse(m)
			if err != nil {
				return leadListArgs{}, fmt.Errorf("crm lead repo: parse assignee id %q: %w", m, err)
			}
			a.OwnerMembers = append(a.OwnerMembers, pgconv.PgUUID(id))
		}
	}
	if f.BatchID != "" {
		batch, err := uuid.Parse(f.BatchID)
		if err != nil {
			return leadListArgs{}, fmt.Errorf("crm lead repo: parse batch id %q: %w", f.BatchID, err)
		}
		a.BatchID = pgconv.PgUUID(batch)
	}
	return a, nil
}

func temperaturesParam(ts []crmlead.Temperature) []string {
	if len(ts) == 0 {
		return nil
	}
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.String()
	}
	return out
}

// bind sets the keyset bound of one segment: the cursor's values when it stands in this segment, else the
// first page's bounds for the direction.
func (a *leadListArgs) bind(desc bool, c pagination.Cursor, inSegment bool) {
	if !inSegment {
		c = pagination.Cursor{}
	}
	a.CursorTime = pgconv.PgRequiredTimestamp(pagination.FirstPageTime(desc))
	a.CursorText = pagination.FirstPageText(desc)
	a.CursorNum = pagination.FirstPageNum(desc)
	a.CursorID = pgconv.PgUUID(uuid.Max)
	if !desc {
		a.CursorID = pgconv.PgUUID(uuid.Nil)
	}
	if c.ID == "" {
		return
	}
	a.CursorID = uuidParamOpt(c.ID)
	if !c.SortValue.IsZero() {
		a.CursorTime = pgconv.PgRequiredTimestamp(c.SortValue)
	}
	if c.Text != nil {
		a.CursorText = *c.Text
	}
	if c.Num != nil {
		a.CursorNum = *c.Num
	}
}

// leadSegment is one walk statement of a sort: the whole list of a sort without nulls, or its value or null segment.
type leadSegment struct {
	statement string
	nulls     bool
}

// leadSort is one offered sort: its segments in the order the sort walks them (the null segment first or last), the cursor of a row and the sort's total
// order, nulls and the id tiebreak included. A package-level map of pure functions is configuration, not state.
type leadSort struct {
	segments []leadSegment
	cursor   func(db.CrmCrmLead) pagination.Cursor
	order    func(a, b db.CrmCrmLead) int
}

func timeCursor(t pgtype.Timestamptz, id pgtype.UUID) pagination.Cursor {
	if !t.Valid {
		return pagination.Cursor{Null: true, ID: uuidStringOrEmpty(id)}
	}
	return pagination.Cursor{SortValue: t.Time, ID: uuidStringOrEmpty(id)}
}

func createdOf(r db.CrmCrmLead) pgtype.Timestamptz       { return r.CreatedAt }
func lastContactedOf(r db.CrmCrmLead) pgtype.Timestamptz { return r.LastContactedAt }
func nextFollowUpOf(r db.CrmCrmLead) pgtype.Timestamptz  { return r.NextFollowUpAt }

var leadSorts = map[string]leadSort{
	"created:desc": {
		segments: []leadSegment{{"WalkCrmLeadsByCreatedDesc", false}},
		order:    byTime(createdOf, true, false),
		cursor:   func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.CreatedAt, r.ID) },
	},
	"created:asc": {
		segments: []leadSegment{{"WalkCrmLeadsByCreatedAsc", false}},
		order:    byTime(createdOf, false, false),
		cursor:   func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.CreatedAt, r.ID) },
	},
	"last_contacted:desc": {
		segments: []leadSegment{{"WalkCrmLeadsByLastContactedDesc", false}, {"WalkCrmLeadsByLastContactedNullsDesc", true}},
		order:    byTime(lastContactedOf, true, false),
		cursor:   func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.LastContactedAt, r.ID) },
	},
	"last_contacted:asc": { // the never contacted come first
		segments: []leadSegment{{"WalkCrmLeadsByLastContactedNullsAsc", true}, {"WalkCrmLeadsByLastContactedAsc", false}},
		order:    byTime(lastContactedOf, false, true),
		cursor:   func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.LastContactedAt, r.ID) },
	},
	"next_follow_up:asc": {
		segments: []leadSegment{{"WalkCrmLeadsByNextFollowUpAsc", false}, {"WalkCrmLeadsByNextFollowUpNullsAsc", true}},
		order:    byTime(nextFollowUpOf, false, false),
		cursor:   func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.NextFollowUpAt, r.ID) },
	},
	"name:asc": {
		segments: []leadSegment{{"WalkCrmLeadsByNameAsc", false}},
		order:    byName(false),
		cursor:   nameCursor,
	},
	"name:desc": {
		segments: []leadSegment{{"WalkCrmLeadsByNameDesc", false}},
		order:    byName(true),
		cursor:   nameCursor,
	},
	"temperature:desc": {
		segments: []leadSegment{{"WalkCrmLeadsByTemperatureDesc", false}},
		order:    byTemperature,
		cursor: func(r db.CrmCrmLead) pagination.Cursor {
			var rank int64
			if r.TemperatureRank != nil {
				rank = int64(*r.TemperatureRank)
			}
			return pagination.Cursor{Num: &rank, SortValue: r.CreatedAt.Time, ID: uuidStringOrEmpty(r.ID)}
		},
	},
}

func nameCursor(r db.CrmCrmLead) pagination.Cursor {
	key := ""
	if r.ContactNameKey != nil {
		key = *r.ContactNameKey
	}
	return pagination.Cursor{Text: &key, ID: uuidStringOrEmpty(r.ID)}
}

// ListPage satisfies [crmlead.Repository]: the list in its default order (created:desc), as the commands
// that walk leads read it. GUC bound from the explicit tenantID (ADR 0062). A page may be short with has_more (the scan budget); the caller follows
// the cursor.
func (r *CrmLeadRepository) ListPage(ctx context.Context, tenantID tenancy.ID, filter crmlead.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*crmlead.CrmLead], error) {
	sort := listquery.Sort{Key: "created", Dir: listquery.Desc}
	page, err := r.listRows(ctx, tenantID, filter, sort, cursor, pageSize, pagination.BindTenant(pagination.ListCrmLeadsBulk, tenantID), false)
	if err != nil {
		return pagination.Page[*crmlead.CrmLead]{}, err
	}
	items := make([]*crmlead.CrmLead, len(page.Items))
	for i, row := range page.Items {
		if items[i], err = rowToLead(row); err != nil {
			return pagination.Page[*crmlead.CrmLead]{}, err
		}
	}
	return pagination.Page[*crmlead.CrmLead]{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// ListSorted is the Leads list in the sort the client asked: a keyset page whose cursor carries the sort it was issued for. The reader runs custom
// plans (its statements carry catch-all filter arms). A page may be short, even empty, with has_more: the walk spent its scan budget before the page
// filled, and the cursor stands on the last row it scanned.
func (r *CrmLeadRepository) ListSorted(ctx context.Context, tenantID tenancy.ID, filter crmlead.ListFilter, sort listquery.Sort, cursor pagination.Cursor, pageSize int) (pagination.Page[crmlead.Listed], error) {
	page, err := r.listRows(ctx, tenantID, filter, sort, cursor, pageSize, pagination.BindTenant(pagination.ListCrmLeads, tenantID), true)
	if err != nil {
		return pagination.Page[crmlead.Listed]{}, err
	}
	items := make([]crmlead.Listed, len(page.Items))
	for i, row := range page.Items {
		l, err := rowToLead(row)
		if err != nil {
			return pagination.Page[crmlead.Listed]{}, err
		}
		items[i] = crmlead.Listed{Lead: l, LastContactedAt: pgconv.TimeFromPg(row.LastContactedAt), NextFollowUpAt: pgconv.TimeFromPg(row.NextFollowUpAt)}
	}
	return pagination.Page[crmlead.Listed]{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// CountCapped counts the leads the filter keeps, reading at most limit of them (ADR 0094).
func (r *CrmLeadRepository) CountCapped(ctx context.Context, tenantID tenancy.ID, f crmlead.ListFilter, limit int) (int, error) {
	if f.Owner.Restricted && len(f.Owner.Members) == 0 && !f.Owner.Pool {
		return 0, nil // nobody, as the list
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("crm lead repo: parse tenant id %q: %w", tenantID, err)
	}
	args, err := newLeadListArgs(pgconv.PgUUID(tid), f, 0)
	if err != nil {
		return 0, err
	}
	args.RowCap = int32(limit) //nolint:gosec // G115: at most one past the export cap
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if f.BatchID != "" {
			n, err = r.q.WithTx(tx).CountBatchLeadsCapped(ctx, args.forCountBatchLeadsCapped())
			return err
		}
		n, err = r.q.WithTx(tx).CountLeadsCapped(ctx, args.forCountLeadsCapped())
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("crm lead repo: count: %w", err)
	}
	return int(n), nil
}

// listRows is one page of the list in the sort: the handover batch's own statement, or the walks of lead_walk_pg.go, the rows read by id in the order the
// walks answered them, all in one snapshot. A short page (the walk spent its budget) carries the cursor of the last row it scanned, sealed under bind;
// sortKeyed says the cursors name their sort (the sorted list's do, the bulk walk's do not).
func (r *CrmLeadRepository) listRows(ctx context.Context, tenantID tenancy.ID, f crmlead.ListFilter, sort listquery.Sort, cursor pagination.Cursor, pageSize int, bind pagination.Binding, sortKeyed bool) (pagination.Page[db.CrmCrmLead], error) {
	clamped := pagination.ClampPageSize(pageSize)
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[db.CrmCrmLead]{}, fmt.Errorf("crm lead repo: parse tenant id %q: %w", tenantID, err)
	}
	limit := clamped + 1 // the look-ahead row of ADR 0038
	var rows []db.CrmCrmLead
	var resume *pagination.Cursor
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if f.BatchID != "" {
			rows, err = pageBatch(ctx, q, pgconv.PgUUID(tid), f, sort, cursor, int32(limit)) //nolint:gosec // G115: at most 201
			return err
		}
		keys, stop, err := r.walkLeads(ctx, q, pgconv.PgUUID(tid), f, sort, cursor, limit)
		if err != nil {
			return fmt.Errorf("crm lead repo: list page: %w", err)
		}
		resume = stop
		rows, err = leadsByKeys(ctx, q, pgconv.PgUUID(tid), keys)
		return err
	})
	if err != nil {
		return pagination.Page[db.CrmCrmLead]{}, err
	}
	keyOf := func(c pagination.Cursor) pagination.Cursor {
		if sortKeyed {
			c.Key = sort.String() // the cursor of the sorted list names its sort; the bulk walk's is the default sort's alone
		}
		return c
	}
	if resume != nil {
		*resume = keyOf(*resume)
	}
	ls := leadSorts[sort.String()]
	return pagination.BuildWalkPage(rows, clamped, resume, bind, func(row db.CrmCrmLead) pagination.Cursor { return keyOf(ls.cursor(row)) })
}

// pageBatch reads one page (limit rows) of the handover batch: the leads one handover moved, newest first, by the batch's own statement (bounded by the
// batch, not the company). It serves created:desc only.
func pageBatch(ctx context.Context, q *db.Queries, tid pgtype.UUID, f crmlead.ListFilter, sort listquery.Sort, c pagination.Cursor, limit int32) ([]db.CrmCrmLead, error) {
	if sort.String() != "created:desc" {
		return nil, ErrViewNeedsDefaultSort
	}
	if f.Owner.Restricted && len(f.Owner.Members) == 0 && !f.Owner.Pool {
		return nil, nil // nobody: an empty page, never the company
	}
	a, err := newLeadListArgs(tid, f, limit)
	if err != nil {
		return nil, err
	}
	a.bind(true, c, true)
	return q.ListBatchCrmLeadsPage(ctx, a.forListBatchCrmLeadsPage())
}

// leadsByKeys reads the leads of the keys a walk answered, in the keys' order.
func leadsByKeys(ctx context.Context, q *db.Queries, tid pgtype.UUID, keys []db.CrmCrmLead) ([]db.CrmCrmLead, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ids := make([]pgtype.UUID, len(keys))
	for i, k := range keys {
		ids[i] = k.ID
	}
	rows, err := q.ListCrmLeadsByIDs(ctx, db.ListCrmLeadsByIDsParams{TenantID: tid, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: read the page's leads: %w", err)
	}
	byID := make(map[pgtype.UUID]db.CrmCrmLead, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	out := make([]db.CrmCrmLead, 0, len(keys))
	for _, k := range keys {
		if row, ok := byID[k.ID]; ok { // one snapshot reads the walk and the page, and a lead is never deleted
			out = append(out, row)
		}
	}
	return out, nil
}

// GetListed reads one lead with the projections the list shows.
func (r *CrmLeadRepository) GetListed(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) (crmlead.Listed, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return crmlead.Listed{}, fmt.Errorf("crm lead repo: parse id %q: %w", id, err)
	}
	var out crmlead.Listed
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetCrmLeadByID(ctx, pgconv.PgUUID(lid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return crmlead.ErrNotFound
			}
			return fmt.Errorf("crm lead repo: get by id: %w", err)
		}
		l, err := rowToLead(row)
		if err != nil {
			return err
		}
		out = crmlead.Listed{Lead: l, LastContactedAt: pgconv.TimeFromPg(row.LastContactedAt), NextFollowUpAt: pgconv.TimeFromPg(row.NextFollowUpAt)}
		return nil
	})
	return out, err
}

// byTime orders rows by a time column in dir, rows without a value (nullsFirst or last) by id in dir, then ties by id.
func byTime(col func(db.CrmCrmLead) pgtype.Timestamptz, desc, nullsFirst bool) func(a, b db.CrmCrmLead) int {
	return func(a, b db.CrmCrmLead) int {
		ta, tb := col(a), col(b)
		switch {
		case ta.Valid && tb.Valid:
			if c := ta.Time.Compare(tb.Time); c != 0 {
				return dirSign(c, desc)
			}
		case ta.Valid != tb.Valid:
			if ta.Valid == nullsFirst { // a has a value and nulls come first, or a is null and they come last
				return 1
			}
			return -1
		}
		return dirSign(strings.Compare(uuidStringOrEmpty(a.ID), uuidStringOrEmpty(b.ID)), desc)
	}
}

func dirSign(c int, desc bool) int {
	if desc {
		return -c
	}
	return c
}

// byName orders by the stored key, which is COLLATE "C" (migration 20261126100033): byte order, exactly what
// strings.Compare does, so the merge of several members' pages is the order Postgres gives the whole list
// (TestLeadSorts_TeamMergeOrdersAsPostgresDoes).
func byName(desc bool) func(a, b db.CrmCrmLead) int {
	key := func(r db.CrmCrmLead) string {
		if r.ContactNameKey == nil {
			return ""
		}
		return *r.ContactNameKey
	}
	return func(a, b db.CrmCrmLead) int {
		if c := strings.Compare(key(a), key(b)); c != 0 {
			return dirSign(c, desc)
		}
		return dirSign(strings.Compare(uuidStringOrEmpty(a.ID), uuidStringOrEmpty(b.ID)), desc)
	}
}

// byTemperature is hottest first, newest first within a rank.
func byTemperature(a, b db.CrmCrmLead) int {
	rank := func(r db.CrmCrmLead) int16 {
		if r.TemperatureRank == nil {
			return 0
		}
		return *r.TemperatureRank
	}
	if c := cmp.Compare(rank(b), rank(a)); c != 0 {
		return c
	}
	return byTime(createdOf, true, false)(a, b)
}
