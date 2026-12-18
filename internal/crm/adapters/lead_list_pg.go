// lead_list_pg.go — the lead list reads (ListSorted, GetListed) and the command-side ListPage. Tenant-scoped
// through [pg.TxScopeTenant]: the transaction binds app.tenant_id from the explicit tenant id (ADR 0062).
package adapters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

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

//go:generate go run ./leadlistsgen

// ErrViewNeedsDefaultSort is a handover batch, ?missing= or imported-source list asked for a sort its statement does not serve (the port offers
// that view only its default, ListSpec.ViewSorts): a handler bug, never the client's.
var ErrViewNeedsDefaultSort = errors.New("crm lead list: the handover batch and ?missing= views serve only created:desc")

// leadListArgs is every parameter any lead list statement takes; its field names are the sqlc Params'
// (lead_list_args_gen.go copies them into each statement's own struct).
type leadListArgs struct {
	TenantID pgtype.UUID
	BatchID  pgtype.UUID
	PageSize int32
	Missing  string

	OwnerRestricted bool
	OwnerMember     pgtype.UUID // the one assignee of the unit read; invalid = none (the pool alone, or no owner filter)
	OwnerPool       bool

	Stages, Temperatures                                                            []string
	SourceSet, WantPurchased, WantManual, WantImported                              bool
	Cities, Districts, States, Pincodes, BusinessTypes, MedicineSystems             []string
	ProductRanges, DosageForms                                                      []string
	NamePrefix, PhoneExact, PhonePrefix, Gstin                                      *string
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
		NamePrefix: pgconv.ZeroToNil(strings.TrimSpace(f.NameQuery)), PhoneExact: pgconv.ZeroToNil(f.PhoneExact), PhonePrefix: pgconv.ZeroToNil(f.PhonePrefix),
		Gstin:       pgconv.ZeroToNil(strings.ToUpper(strings.TrimSpace(f.GSTIN))),
		CreatedFrom: pgconv.PgTimestampPtr(f.Created.From), CreatedTo: pgconv.PgTimestampPtr(f.Created.To),
		ConvertedFrom: pgconv.PgTimestampPtr(f.Converted.From), ConvertedTo: pgconv.PgTimestampPtr(f.Converted.To),
		LastContactedFrom: pgconv.PgTimestampPtr(f.LastContacted.From), LastContactedTo: pgconv.PgTimestampPtr(f.LastContacted.To),
		NotContactedSince: pgconv.PgTimestampPtr(f.NotContactedSince),
		FollowUpFrom:      pgconv.PgTimestampPtr(f.FollowUp.From), FollowUpTo: pgconv.PgTimestampPtr(f.FollowUp.To),
		NoFollowUp: f.NoFollowUp, HasPhone: f.HasPhone, HasGstFlag: f.HasGST, HasDrugLicenceFlag: f.HasDrugLicence,
	}
	if len(f.Cities) > 0 {
		for _, c := range f.Cities {
			a.Cities = append(a.Cities, crmlead.CityKey(c))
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
	switch {
	case len(f.Owner.Members) > 1:
		return leadListArgs{}, errors.New("crm lead repo: a statement reads one assignee; pageRows splits an owner filter")
	case len(f.Owner.Members) == 1:
		m, err := uuid.Parse(f.Owner.Members[0])
		if err != nil {
			return leadListArgs{}, fmt.Errorf("crm lead repo: parse assignee id %q: %w", f.Owner.Members[0], err)
		}
		a.OwnerMember = pgconv.PgUUID(m)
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

// leadSorter runs one list statement with its keyset bound and filters set in a.
type leadSorter func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error)

// leadSort is one offered sort: its statements and where its nulls go. A package-level map of pure
// functions is configuration, not state.
type leadSort struct {
	company      leadSorter // the non-null segment (the whole list for a sort without nulls)
	companyNulls leadSorter // the null segment; nil for a sort that has none
	nullsFirst   bool
	cursor       func(db.CrmCrmLead) pagination.Cursor
	order        func(a, b db.CrmCrmLead) int // the sort's total order, nulls and the id tiebreak included
}

func timeCursor(t pgtype.Timestamptz, id pgtype.UUID) pagination.Cursor {
	if !t.Valid {
		return pagination.Cursor{Null: true, ID: uuidStringOrEmpty(id)}
	}
	return pagination.Cursor{SortValue: t.Time, ID: uuidStringOrEmpty(id)}
}

var leadSorts = map[string]leadSort{
	"created:desc": {
		order: byTime(func(r db.CrmCrmLead) pgtype.Timestamptz { return r.CreatedAt }, true, false),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByCreatedDesc(ctx, a.forListCrmLeadsByCreatedDesc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.CreatedAt, r.ID) },
	},
	"created:asc": {
		order: byTime(func(r db.CrmCrmLead) pgtype.Timestamptz { return r.CreatedAt }, false, false),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByCreatedAsc(ctx, a.forListCrmLeadsByCreatedAsc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.CreatedAt, r.ID) },
	},
	"last_contacted:desc": {
		nullsFirst: false,
		order:      byTime(func(r db.CrmCrmLead) pgtype.Timestamptz { return r.LastContactedAt }, true, false),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedDesc(ctx, a.forListCrmLeadsByLastContactedDesc())
		},
		companyNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedNullsDesc(ctx, a.forListCrmLeadsByLastContactedNullsDesc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.LastContactedAt, r.ID) },
	},
	"last_contacted:asc": {
		nullsFirst: true,
		order:      byTime(func(r db.CrmCrmLead) pgtype.Timestamptz { return r.LastContactedAt }, false, true),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedAsc(ctx, a.forListCrmLeadsByLastContactedAsc())
		},
		companyNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByLastContactedNullsAsc(ctx, a.forListCrmLeadsByLastContactedNullsAsc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.LastContactedAt, r.ID) },
	},
	"next_follow_up:asc": {
		nullsFirst: false,
		order:      byTime(func(r db.CrmCrmLead) pgtype.Timestamptz { return r.NextFollowUpAt }, false, false),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNextFollowUpAsc(ctx, a.forListCrmLeadsByNextFollowUpAsc())
		},
		companyNulls: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNextFollowUpNullsAsc(ctx, a.forListCrmLeadsByNextFollowUpNullsAsc())
		},
		cursor: func(r db.CrmCrmLead) pagination.Cursor { return timeCursor(r.NextFollowUpAt, r.ID) },
	},
	"name:asc": {
		order: byName(false),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNameAsc(ctx, a.forListCrmLeadsByNameAsc())
		},
		cursor: nameCursor,
	},
	"name:desc": {
		order: byName(true),
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByNameDesc(ctx, a.forListCrmLeadsByNameDesc())
		},
		cursor: nameCursor,
	},
	"temperature:desc": {
		order: byTemperature,
		company: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCrmLeadsByTemperatureDesc(ctx, a.forListCrmLeadsByTemperatureDesc())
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

// leadCursorRows turns a sort's cursor back into the row it stands on (only the sort's own columns and the id are set), so
// rows ordered in the adapter can be told from the ones the cursor has already passed: a row is after the cursor when the
// sort's order puts it after that row. Every sort of leadSorts has one.
var leadCursorRows = map[string]func(pagination.Cursor) db.CrmCrmLead{
	"created:desc":        createdAt,
	"created:asc":         createdAt,
	"last_contacted:desc": timeAt(func(r *db.CrmCrmLead, t pgtype.Timestamptz) { r.LastContactedAt = t }),
	"last_contacted:asc":  timeAt(func(r *db.CrmCrmLead, t pgtype.Timestamptz) { r.LastContactedAt = t }),
	"next_follow_up:asc":  timeAt(func(r *db.CrmCrmLead, t pgtype.Timestamptz) { r.NextFollowUpAt = t }),
	"name:asc":            nameAt,
	"name:desc":           nameAt,
	"temperature:desc": func(c pagination.Cursor) db.CrmCrmLead {
		row := createdAt(c)
		if c.Num != nil {
			rank := int16(*c.Num) //nolint:gosec // a rank is 0 to 3
			row.TemperatureRank = &rank
		}
		return row
	},
}

var createdAt = timeAt(func(r *db.CrmCrmLead, t pgtype.Timestamptz) { r.CreatedAt = t })

// timeAt is the cursor row of a sort on one time column: a null cursor (the null segment) leaves the column unset.
func timeAt(set func(*db.CrmCrmLead, pgtype.Timestamptz)) func(pagination.Cursor) db.CrmCrmLead {
	return func(c pagination.Cursor) db.CrmCrmLead {
		row := db.CrmCrmLead{ID: uuidParamOpt(c.ID)}
		if !c.Null && !c.SortValue.IsZero() {
			set(&row, pgconv.PgRequiredTimestamp(c.SortValue))
		}
		return row
	}
}

func nameAt(c pagination.Cursor) db.CrmCrmLead {
	return db.CrmCrmLead{ID: uuidParamOpt(c.ID), ContactNameKey: c.Text}
}

// pageUnit reads one page (limit rows) of the list under f in sort order, starting after c. A sort with a
// null segment walks the segments in its order and fills a short page from the next one.
func (r *CrmLeadRepository) pageUnit(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, f crmlead.ListFilter, sort listquery.Sort, c pagination.Cursor, limit int32) ([]db.CrmCrmLead, error) {
	a, err := newLeadListArgs(tenantID, f, limit)
	if err != nil {
		return nil, err
	}
	if f.Owner.Restricted && len(f.Owner.Members) == 0 && !f.Owner.Pool {
		return nil, nil // nobody: an empty page, never the company
	}
	desc := sort.Desc()
	if view := viewStatement(f); view != nil {
		if sort.String() != "created:desc" {
			return nil, ErrViewNeedsDefaultSort
		}
		a.bind(true, c, true)
		return view(ctx, q, a)
	}
	if run := importedMemberRead(a, sort); run != nil {
		a.bind(desc, c, true)
		return run(ctx, q, a)
	}
	ls, ok := leadSorts[sort.String()]
	if !ok {
		return nil, fmt.Errorf("crm lead list: sort %q is not served", sort)
	}
	type segment struct {
		nulls bool
		run   leadSorter
	}
	segs := []segment{{false, ls.company}}
	nulls := ls.companyNulls
	if nulls != nil {
		if ls.nullsFirst {
			segs = []segment{{true, nulls}, segs[0]}
		} else {
			segs = append(segs, segment{true, nulls})
		}
	}
	start := resumeSegment(c, ls.nullsFirst, len(segs))
	var out []db.CrmCrmLead
	for i := start; i < len(segs) && len(out) < int(limit); i++ {
		a.PageSize = limit - int32(len(out)) //nolint:gosec // bounded by limit, itself ≤ 201
		a.bind(desc, c, i == start)
		rows, err := segs[i].run(ctx, q, a)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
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
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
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

// pageRows reads one page of the list. An owner filter naming several assignees (a team's book, with or
// without the pool) is read one assignee at a time, each through that assignee's own index range and
// ordered by the sort's index, and the pages are merged: the work is bounded by the assignees times the page,
// never by the company or by an assignee's whole book. (One statement over all of them would read a
// member's index range through a join, which the planner prices on a company-wide row estimate and
// answers with a sort of each member's whole book.)
func (r *CrmLeadRepository) pageRows(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, f crmlead.ListFilter, sort listquery.Sort, c pagination.Cursor, limit int32) ([]db.CrmCrmLead, error) {
	if strings.TrimSpace(f.NameQuery) != "" && sort.Key != "name" && viewStatement(f) == nil {
		return r.pageNamed(ctx, q, tenantID, f, sort, c, limit)
	}
	units := filterUnits(f)
	if len(units) <= 1 {
		return r.pageUnit(ctx, q, tenantID, f, sort, c, limit)
	}
	ls, ok := leadSorts[sort.String()]
	if !ok {
		return nil, fmt.Errorf("crm lead list: sort %q is not served", sort)
	}
	var merged []db.CrmCrmLead
	for _, fu := range units {
		rows, err := r.pageUnit(ctx, q, tenantID, fu, sort, c, limit)
		if err != nil {
			return nil, err
		}
		merged = append(merged, rows...)
	}
	slices.SortStableFunc(merged, ls.order)
	return merged[:min(len(merged), int(limit))], nil
}

// pageNamed reads one page of a name search under a sort other than the name sorts. A search names its leads by prefix of the
// name key, which no index serves in another sort's order, so the matches are read through the name index (ListCrmLeadsByNamePrefix), at
// most [crmlead.MaxNameSearch] of them over the whole owner filter, in no order (more is [crmlead.ErrNameSearchTooBroad], counted over the
// caller's own leads and every other filter, never the company's), then ordered by the sort and cut after the cursor here. No
// statement sorts a set the data grows: the read is a walk of an index under its LIMIT, which the plan gate holds.
func (r *CrmLeadRepository) pageNamed(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, f crmlead.ListFilter, sort listquery.Sort, c pagination.Cursor, limit int32) ([]db.CrmCrmLead, error) {
	ls, ok := leadSorts[sort.String()]
	if !ok {
		return nil, fmt.Errorf("crm lead list: sort %q is not served", sort)
	}
	units := ownerUnits(f.Owner)
	if len(units) == 0 {
		units = []crmlead.OwnerFilter{f.Owner}
	}
	var matches []db.CrmCrmLead
	for _, u := range units {
		fu := f
		fu.Owner = u
		if fu.Owner.Restricted && len(fu.Owner.Members) == 0 && !fu.Owner.Pool {
			continue // nobody: no leads, never the company's
		}
		a, err := newLeadListArgs(tenantID, fu, int32(crmlead.MaxNameSearch+1-len(matches))) //nolint:gosec // at most 501
		if err != nil {
			return nil, err
		}
		rows, err := q.ListCrmLeadsByNamePrefix(ctx, a.forListCrmLeadsByNamePrefix())
		if err != nil {
			return nil, err
		}
		if matches = append(matches, rows...); len(matches) > crmlead.MaxNameSearch {
			return nil, crmlead.ErrNameSearchTooBroad
		}
	}
	slices.SortStableFunc(matches, ls.order)
	if c.ID != "" {
		at := leadCursorRows[sort.String()](c)
		start := slices.IndexFunc(matches, func(row db.CrmCrmLead) bool { return ls.order(row, at) > 0 })
		if start < 0 {
			return nil, nil
		}
		matches = matches[start:]
	}
	return matches[:min(len(matches), int(limit))], nil
}

// filterUnits splits a filter into the filters each one read serves from one index range in the sort's order: one per assignee (and the pool),
// and across those, one per city when several cities are asked (at most [crmlead.MaxCityFilter]), else one per stage when several stages
// are. The statements walk (tenant, city or stage, the sort's key, id) for one value; over several values they would Sort every lead of
// them, so the page merges the per-value pages instead (the work is the values times the page, never the matches). A stage beside
// several cities stays a residual of each city's range.
func filterUnits(f crmlead.ListFilter) []crmlead.ListFilter {
	if len(f.Cities) > 0 {
		f.Cities = crmlead.CityKeys(f.Cities) // one unit a city_key, whoever built the filter
	}
	owners := ownerUnits(f.Owner)
	if len(owners) == 0 {
		owners = []crmlead.OwnerFilter{f.Owner}
	}
	var values []crmlead.ListFilter
	switch {
	case len(f.Cities) > 1:
		for _, city := range f.Cities {
			v := f
			v.Cities = []string{city}
			values = append(values, v)
		}
	case len(f.Cities) == 0 && len(f.Stages) > 1:
		for _, st := range f.Stages {
			v := f
			v.Stages = []crmlead.Stage{st}
			values = append(values, v)
		}
	default:
		values = []crmlead.ListFilter{f}
	}
	out := make([]crmlead.ListFilter, 0, len(values)*len(owners))
	for _, v := range values {
		for _, o := range owners {
			v.Owner = o
			out = append(out, v)
		}
	}
	return out
}

// ownerUnits splits a restricted owner filter into one filter per assignee, and one for the pool.
func ownerUnits(o crmlead.OwnerFilter) []crmlead.OwnerFilter {
	if !o.Restricted {
		return nil
	}
	units := make([]crmlead.OwnerFilter, 0, len(o.Members)+1)
	for _, m := range o.Members {
		units = append(units, crmlead.OwnerFilter{Restricted: true, Members: []string{m}})
	}
	if o.Pool {
		units = append(units, crmlead.OwnerFilter{Restricted: true, Members: []string{}, Pool: true})
	}
	return units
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
	return byTime(func(r db.CrmCrmLead) pgtype.Timestamptz { return r.CreatedAt }, true, false)(a, b)
}

// resumeSegment is the segment a walk resumes in: a first page starts at the first; a cursor stands in the
// null segment when it says so, else in the non-null one. Segments are [non-null, nulls], or [nulls,
// non-null] for a nulls-first sort; a sort without nulls has one.
func resumeSegment(c pagination.Cursor, nullsFirst bool, segments int) int {
	if c.ID == "" || segments < 2 || c.Null == nullsFirst {
		return 0
	}
	return 1
}

// viewStatement is the statement of a view that has one of its own (created:desc only, ListSpec.ViewSorts), or
// nil: the handover batch and the customers of ?missing= (an imported lead is a lead of any stage, so the
// imported source reads the ordinary statement through its own partial index), each because its ordinary
// statement fails its plan gate (see batchStatement and customerStatement in leadlistsgen).
func viewStatement(f crmlead.ListFilter) leadSorter {
	switch {
	case f.BatchID != "":
		return func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListBatchCrmLeadsPage(ctx, a.forListBatchCrmLeadsPage())
		}
	case f.Missing != "":
		return func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListCustomerCrmLeadsPage(ctx, a.forListCustomerCrmLeadsPage())
		}
	}
	return nil
}

// importedMemberRead is the walk of one member's imported leads (ListImportedMemberCrmLeadsBy*), or nil: the unit is the imported source
// alone, restricted to one member (the filter's arm on imported_assignee_membership_id), read in created order, either way. Every other
// unit reads its sort's ordinary statement.
func importedMemberRead(a leadListArgs, sort listquery.Sort) leadSorter {
	if !(a.SourceSet && a.WantImported && !a.WantPurchased && !a.WantManual && a.OwnerRestricted && !a.OwnerPool && a.OwnerMember.Valid) {
		return nil
	}
	switch sort.String() {
	case "created:desc":
		return func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListImportedMemberCrmLeadsByCreatedDesc(ctx, a.forListImportedMemberCrmLeadsByCreatedDesc())
		}
	case "created:asc":
		return func(ctx context.Context, q *db.Queries, a leadListArgs) ([]db.CrmCrmLead, error) {
			return q.ListImportedMemberCrmLeadsByCreatedAsc(ctx, a.forListImportedMemberCrmLeadsByCreatedAsc())
		}
	}
	return nil
}
