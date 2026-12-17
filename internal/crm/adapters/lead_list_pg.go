// lead_list_pg.go — the lead list reads (ListSorted, GetListed) and the command-side ListPage. Tenant-scoped
// through [pg.TxScopeTenant]: the transaction binds app.tenant_id from the explicit tenant id (ADR 0062).
package adapters

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrViewNeedsDefaultSort is a handover or ?missing= list asked for a sort its statement does not serve
// (the port offers such a view only its default, ListSpec.ViewSorts): a handler bug, never the client's.
var ErrViewNeedsDefaultSort = errors.New("crm lead list: this view serves only created:desc")

// leadListArgs is every parameter any lead list statement takes; its field names are the sqlc Params'
// (lead_list_args_gen.go copies them into each statement's own struct).
type leadListArgs struct {
	TenantID pgtype.UUID
	BatchID  pgtype.UUID
	PageSize int32
	Missing  string

	Members         []pgtype.UUID
	OwnerRestricted bool
	OwnerMembers    []pgtype.UUID
	OwnerPool       bool

	Stages, Temperatures                                                            []string
	SourceSet, WantPurchased, WantManual, WantImported                              bool
	Cities, Districts, States, Pincodes, BusinessTypes, MedicineSystems             []string
	ProductRanges, DosageForms                                                      []string
	NameQuery, PhoneExact, PhonePrefix, Gstin                                       *string
	CreatedFrom, CreatedTo, ConvertedFrom, ConvertedTo                              pgtype.Timestamptz
	LastContactedFrom, LastContactedTo, NotContactedSince, FollowUpFrom, FollowUpTo pgtype.Timestamptz
	NoFollowUp, HasPhone, HasGstFlag, HasDrugLicenceFlag                            bool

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
		ProductRanges: nullableTextArray(f.ProductRanges), DosageForms: nullableTextArray(f.DosageForms),
		NameQuery: nameQueryPattern(f.NameQuery), PhoneExact: pgconv.ZeroToNil(f.PhoneExact), PhonePrefix: pgconv.ZeroToNil(f.PhonePrefix),
		Gstin:       pgconv.ZeroToNil(strings.ToUpper(strings.TrimSpace(f.GSTIN))),
		CreatedFrom: pgconv.PgTimestampPtr(f.Created.From), CreatedTo: pgconv.PgTimestampPtr(f.Created.To),
		ConvertedFrom: pgconv.PgTimestampPtr(f.Converted.From), ConvertedTo: pgconv.PgTimestampPtr(f.Converted.To),
		LastContactedFrom: pgconv.PgTimestampPtr(f.LastContacted.From), LastContactedTo: pgconv.PgTimestampPtr(f.LastContacted.To),
		NotContactedSince: pgconv.PgTimestampPtr(f.NotContactedSince),
		FollowUpFrom:      pgconv.PgTimestampPtr(f.FollowUp.From), FollowUpTo: pgconv.PgTimestampPtr(f.FollowUp.To),
		NoFollowUp: f.NoFollowUp, HasPhone: f.HasPhone, HasGstFlag: f.HasGST, HasDrugLicenceFlag: f.HasDrugLicence,
		OwnerMembers: []pgtype.UUID{},
	}
	if len(f.Cities) > 0 {
		for _, c := range f.Cities {
			a.Cities = append(a.Cities, strings.ToLower(strings.TrimSpace(c)))
		}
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
		a.OwnerMembers = uuidArrayOpt(f.Owner.Members)
		if a.OwnerMembers == nil {
			a.OwnerMembers = []pgtype.UUID{}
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
func (a *leadListArgs) bind(kind pagination.ValueKind, desc bool, c pagination.Cursor, inSegment bool) {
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
	_ = kind
}

// leadSorter runs one list statement with its keyset bound and filters set in a.
type leadSorter func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error)

// leadSort is one offered sort: its statements and where its nulls go. A package-level map of pure
// functions is configuration, not state.
type leadSort struct {
	company, scoped           leadSorter // the non-null segment (the whole list for a sort without nulls)
	companyNulls, scopedNulls leadSorter // the null segment; nil for a sort that has none
	nullsFirst                bool
	kind                      pagination.ValueKind
	cursor                    func(db.CrmCrmLead) pagination.Cursor
}

func timeCursor(t pgtype.Timestamptz, id pgtype.UUID) pagination.Cursor {
	if !t.Valid {
		return pagination.Cursor{Null: true, ID: uuidStringOrEmpty(id)}
	}
	return pagination.Cursor{SortValue: t.Time, ID: uuidStringOrEmpty(id)}
}

var leadSorts = map[string]leadSort{
	"created:desc": {
		kind: pagination.ValueTime,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByCreatedDesc(ctx, a.forListCrmLeadsByCreatedDesc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByCreatedDesc(ctx, a.forListCrmLeadsOfMembersByCreatedDesc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.CreatedAt, r.ID) },
	},
	"created:asc": {
		kind: pagination.ValueTime,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByCreatedAsc(ctx, a.forListCrmLeadsByCreatedAsc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByCreatedAsc(ctx, a.forListCrmLeadsOfMembersByCreatedAsc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.CreatedAt, r.ID) },
	},
	"last_contacted:desc": {
		kind: pagination.ValueTime.Nullable(), nullsFirst: false,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedDesc(ctx, a.forListCrmLeadsByLastContactedDesc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByLastContactedDesc(ctx, a.forListCrmLeadsOfMembersByLastContactedDesc())
		},
		companyNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedNullsDesc(ctx, a.forListCrmLeadsByLastContactedNullsDesc())
		},
		scopedNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByLastContactedNullsDesc(ctx, a.forListCrmLeadsOfMembersByLastContactedNullsDesc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.LastContactedAt, r.ID) },
	},
	"last_contacted:asc": {
		kind: pagination.ValueTime.Nullable(), nullsFirst: true,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedAsc(ctx, a.forListCrmLeadsByLastContactedAsc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByLastContactedAsc(ctx, a.forListCrmLeadsOfMembersByLastContactedAsc())
		},
		companyNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedNullsAsc(ctx, a.forListCrmLeadsByLastContactedNullsAsc())
		},
		scopedNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByLastContactedNullsAsc(ctx, a.forListCrmLeadsOfMembersByLastContactedNullsAsc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.LastContactedAt, r.ID) },
	},
	"next_follow_up:asc": {
		kind: pagination.ValueTime.Nullable(), nullsFirst: false,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNextFollowUpAsc(ctx, a.forListCrmLeadsByNextFollowUpAsc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByNextFollowUpAsc(ctx, a.forListCrmLeadsOfMembersByNextFollowUpAsc())
		},
		companyNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNextFollowUpNullsAsc(ctx, a.forListCrmLeadsByNextFollowUpNullsAsc())
		},
		scopedNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByNextFollowUpNullsAsc(ctx, a.forListCrmLeadsOfMembersByNextFollowUpNullsAsc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.NextFollowUpAt, r.ID) },
	},
	"name:asc": {
		kind: pagination.ValueText,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNameAsc(ctx, a.forListCrmLeadsByNameAsc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByNameAsc(ctx, a.forListCrmLeadsOfMembersByNameAsc())
		},
		cursor: nameCursor,
	},
	"name:desc": {
		kind: pagination.ValueText,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNameDesc(ctx, a.forListCrmLeadsByNameDesc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByNameDesc(ctx, a.forListCrmLeadsOfMembersByNameDesc())
		},
		cursor: nameCursor,
	},
	"temperature:desc": {
		kind: pagination.ValueTimeNum,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByTemperatureDesc(ctx, a.forListCrmLeadsByTemperatureDesc())
		},
		scoped: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsOfMembersByTemperatureDesc(ctx, a.forListCrmLeadsOfMembersByTemperatureDesc())
		},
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

// pageRows reads one page (limit rows) of the list under f in sort order, starting after c. A sort with a
// null segment walks the segments in its order and fills a short page from the next one.
func (r *CrmLeadRepository) pageRows(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, f crmlead.ListFilter, sort listquery.Sort, c pagination.Cursor, limit int32) ([]db.CrmCrmLead, error) {
	a, err := newLeadListArgs(tenantID, f, limit)
	if err != nil {
		return nil, err
	}
	if f.Owner.Restricted && len(f.Owner.Members) == 0 && !f.Owner.Pool {
		return nil, nil // nobody: an empty page, never the company
	}
	desc := sort.Desc()
	if sort.String() == "created:desc" {
		a.bind(pagination.ValueTime, true, c, true)
		if rows, handled, err := r.dedicatedPage(ctx, q, f, a); handled {
			return rows, err
		}
	} else if f.Missing != "" || f.BatchID != "" {
		return nil, ErrViewNeedsDefaultSort
	}
	ls, ok := leadSorts[sort.String()]
	if !ok {
		return nil, fmt.Errorf("crm lead list: sort %q is not served", sort)
	}
	scoped := f.Owner.Restricted && !f.Owner.Pool && len(f.Owner.Members) > 0
	if scoped {
		a.Members = a.OwnerMembers
	}
	type segment struct {
		nulls bool
		run   leadSorter
	}
	segs := []segment{{false, ls.company}}
	nulls := ls.companyNulls
	if scoped {
		segs[0].run, nulls = ls.scoped, ls.scopedNulls
	}
	if nulls != nil {
		if ls.nullsFirst {
			segs = []segment{{true, nulls}, segs[0]}
		} else {
			segs = append(segs, segment{true, nulls})
		}
	}
	start := 0
	if c.Null || (c.ID != "" && c.SortValue.IsZero() && c.Num == nil && c.Text == nil) {
		start = slicesIndexNulls(len(segs), segs[0].nulls)
	}
	var out []db.CrmCrmLead
	for i := start; i < len(segs) && len(out) < int(limit); i++ {
		a.PageSize = limit - int32(len(out)) //nolint:gosec // bounded by limit, itself ≤ 201
		a.bind(ls.kind, desc, c, i == start)
		rows, err := segs[i].run(ctx, q, a)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// slicesIndexNulls is the index of the null segment: 0 when it comes first, else 1.
func slicesIndexNulls(n int, firstIsNulls bool) int {
	if firstIsNulls || n < 2 {
		return 0
	}
	return 1
}

// dedicatedPage routes created:desc to the statement of its own partial index (the pool, the manual slice,
// the customers, a handover batch); handled false means the company or scoped statement serves it.
func (r *CrmLeadRepository) dedicatedPage(ctx context.Context, q *db.Queries, f crmlead.ListFilter, a leadListArgs) ([]db.CrmCrmLead, bool, error) {
	only := func(s crmlead.Source) bool { return len(f.Sources) == 1 && f.Sources[0] == s }
	switch {
	case f.BatchID != "":
		rows, err := q.ListBatchCrmLeadsPage(ctx, a.forListBatchCrmLeadsPage())
		return rows, true, err
	case only(crmlead.SourceManual) && !f.Owner.PoolOnly():
		rows, err := q.ListManualCrmLeadsPage(ctx, a.forListManualCrmLeadsPage())
		return rows, true, err
	case f.Owner.PoolOnly():
		rows, err := q.ListUnassignedCrmLeadsPage(ctx, a.forListUnassignedCrmLeadsPage())
		return rows, true, err
	case f.Missing != "" || only(crmlead.SourceImported):
		rows, err := q.ListCustomerCrmLeadsPage(ctx, a.forListCustomerCrmLeadsPage())
		return rows, true, err
	}
	return nil, false, nil
}

// ListPage satisfies [crmlead.Repository]: the list in its default order (created:desc), as the commands
// that walk leads read it. GUC bound from the explicit tenantID (ADR 0062).
func (r *CrmLeadRepository) ListPage(ctx context.Context, tenantID tenant.ID, filter crmlead.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*crmlead.CrmLead], error) {
	listed, err := r.listRows(ctx, tenantID, filter, listquery.Sort{Key: "created", Dir: listquery.Desc}, cursor, pageSize)
	if err != nil {
		return pagination.Page[*crmlead.CrmLead]{}, err
	}
	items := make([]*crmlead.CrmLead, len(listed.rows))
	for i, row := range listed.rows {
		l, err := rowToLead(row)
		if err != nil {
			return pagination.Page[*crmlead.CrmLead]{}, err
		}
		items[i] = l
	}
	next := ""
	if listed.hasMore && len(items) > 0 {
		last := items[len(items)-1]
		if next, err = pagination.Encode(pagination.Cursor{SortValue: last.CreatedAt(), ID: last.ID().String()}); err != nil {
			return pagination.Page[*crmlead.CrmLead]{}, err
		}
	}
	return pagination.Page[*crmlead.CrmLead]{Items: items, HasMore: listed.hasMore, NextCursor: next}, nil
}

// ListSorted is the Leads list in the sort the client asked: a keyset page whose cursor carries the sort
// it was issued for. The reader runs custom plans (its statements carry catch-all filter arms).
func (r *CrmLeadRepository) ListSorted(ctx context.Context, tenantID tenant.ID, filter crmlead.ListFilter, sort listquery.Sort, cursor pagination.Cursor, pageSize int) (pagination.Page[crmlead.Listed], error) {
	listed, err := r.listRows(ctx, tenantID, filter, sort, cursor, pageSize)
	if err != nil {
		return pagination.Page[crmlead.Listed]{}, err
	}
	items := make([]crmlead.Listed, len(listed.rows))
	for i, row := range listed.rows {
		l, err := rowToLead(row)
		if err != nil {
			return pagination.Page[crmlead.Listed]{}, err
		}
		items[i] = crmlead.Listed{Lead: l, LastContactedAt: pgconv.TimeFromPg(row.LastContactedAt), NextFollowUpAt: pgconv.TimeFromPg(row.NextFollowUpAt)}
	}
	next := ""
	if listed.hasMore && len(listed.rows) > 0 {
		c := leadSorts[sort.String()].cursor(listed.rows[len(listed.rows)-1])
		c.Key = sort.String()
		if next, err = pagination.Encode(c); err != nil {
			return pagination.Page[crmlead.Listed]{}, err
		}
	}
	return pagination.Page[crmlead.Listed]{Items: items, HasMore: listed.hasMore, NextCursor: next}, nil
}

type listedRows struct {
	rows    []db.CrmCrmLead
	hasMore bool
}

func (r *CrmLeadRepository) listRows(ctx context.Context, tenantID tenant.ID, filter crmlead.ListFilter, sort listquery.Sort, cursor pagination.Cursor, pageSize int) (listedRows, error) {
	clamped := pagination.ClampPageSize(pageSize)
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return listedRows{}, fmt.Errorf("crm lead repo: parse tenant id %q: %w", tenantID, err)
	}
	var rows []db.CrmCrmLead
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		got, err := r.pageRows(ctx, r.q.WithTx(tx), pgconv.PgUUID(tid), filter, sort, cursor, int32(clamped)+1) //nolint:gosec // clamped ≤ 200; +1 is the peek-one-extra row of ADR 0038
		if err != nil {
			return fmt.Errorf("crm lead repo: list page: %w", err)
		}
		rows = got
		return nil
	})
	if err != nil {
		return listedRows{}, err
	}
	out := listedRows{rows: rows}
	if len(rows) > clamped {
		out.hasMore, out.rows = true, rows[:clamped]
	}
	return out, nil
}

// GetListed reads one lead with the projections the list shows.
func (r *CrmLeadRepository) GetListed(ctx context.Context, tenantID tenant.ID, id crmlead.ID) (crmlead.Listed, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return crmlead.Listed{}, fmt.Errorf("crm lead repo: parse id %q: %w", id, err)
	}
	var out crmlead.Listed
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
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

var _ = time.Time{}
