package adapters

// lead_walk_pg.go — the lead list as walks under the LIST SCAN BUDGET (ADR 0089): which walks a read makes (plans), how they run (the shared path of
// pagination.PathOfWalks), which filters each judges as a residual, and how a sort's segments (a nullable sort's values and nulls) share one budget.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// The walk each plan runs: the index its statement's `walk` selector names (the seek).
const (
	leadWalkCompany        = "company"         // the company's index of the sort
	leadWalkAssignee       = "assignee"        // one assignee's
	leadWalkPool           = "pool"            // the leads nobody owns (created and name sorts only)
	leadWalkCity           = "city"            // one city's
	leadWalkStage          = "stage"           // one stage's (the customers, the lost: partial indexes of the created sort)
	leadWalkManual         = "manual"          // the manual slice (created sort only)
	leadWalkImported       = "imported"        // the imported source (created sort only)
	leadWalkImportedMember = "imported_member" // one member's imported leads (created sort only)
)

// leadPlan is one walk of a read: the index it seeks, the value that index pins and the filter it judges the rows of (the unit's own: one assignee, one
// city or one stage, or the whole filter of the company's walk).
type leadPlan struct {
	walk   string
	member pgtype.UUID
	city   *string
	stage  *string
	f      crmlead.ListFilter
	// stageFromFilter says the stage the walk pins is the filter's own (so the stage filter is served), not the customers' stage ?missing= implies.
	stageFromFilter bool
}

// leadPlans are the walks of a read of the sort, none for a scope of nobody. An owner filter is one walk per assignee and one for the pool (each its own
// index range); an unrestricted read is one per city when several cities are asked (at most [crmlead.MaxCityFilter]), else one per stage when several
// stages are, else one walk; each walk judges every other filter as a residual. How many walks one read may make is [pagination.PathOfWalks]'s to say.
func leadPlans(f crmlead.ListFilter, sortKey string) []leadPlan {
	if f.Owner.Restricted && len(f.Owner.Members) == 0 && !f.Owner.Pool {
		return nil // nobody: an empty page, never the company
	}
	units := filterUnits(f)
	plans := make([]leadPlan, len(units))
	for i, u := range units {
		plans[i] = planOf(u, sortKey)
	}
	return plans
}

// filterUnits splits a filter into the filters each one walk serves from one index range: one per assignee (and the pool) when the owner is restricted;
// else one per city when several cities are asked, else one per stage when several stages are (and no city is), else the filter itself. A stage beside
// several cities stays a residual of each city's walk, and a city or a stage beside an owner a residual of the owner's.
func filterUnits(f crmlead.ListFilter) []crmlead.ListFilter {
	if len(f.Cities) > 0 {
		f.Cities = crmlead.CityKeys(f.Cities) // one unit a city_key, whoever built the filter
	}
	if f.Owner.Restricted {
		owners := ownerUnits(f.Owner)
		out := make([]crmlead.ListFilter, len(owners))
		for i, o := range owners {
			out[i] = f
			out[i].Owner = o
		}
		return out
	}
	var out []crmlead.ListFilter
	switch {
	case len(f.Cities) > 1:
		for _, city := range f.Cities {
			v := f
			v.Cities = []string{city}
			out = append(out, v)
		}
	case len(f.Cities) == 0 && len(f.Stages) > 1:
		for _, st := range f.Stages {
			v := f
			v.Stages = []crmlead.Stage{st}
			out = append(out, v)
		}
	default:
		out = []crmlead.ListFilter{f}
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

// planOf picks the index a unit is walked on: the one assignee's (the member's imported leads, when the read is the imported source alone on the
// created sort); the pool's where the sort has one (created and name); else a city's, the customers' stage when ?missing= asks for them or the stage's
// own, the manual slice or the imported source (created sort only); else the company's.
func planOf(u crmlead.ListFilter, sortKey string) leadPlan {
	created := strings.HasPrefix(sortKey, "created:")
	switch {
	case u.Owner.Restricted && len(u.Owner.Members) == 1:
		m := uuidParamOpt(u.Owner.Members[0])
		if created && onlySource(u, crmlead.SourceImported) {
			return leadPlan{walk: leadWalkImportedMember, member: m, f: u}
		}
		return leadPlan{walk: leadWalkAssignee, member: m, f: u}
	case u.Owner.Restricted && u.Owner.Pool:
		if created || strings.HasPrefix(sortKey, "name:") {
			return leadPlan{walk: leadWalkPool, f: u}
		}
	case u.Owner.Restricted:
		// no assignee and no pool is nobody, which leadPlans answered
	case u.Missing != "":
		if len(u.Stages) == 1 {
			st := u.Stages[0].String()
			return leadPlan{walk: leadWalkStage, stage: &st, stageFromFilter: true, f: u}
		}
		customers := crmlead.StageConverted.String() // a customer is a lead at stage converted
		return leadPlan{walk: leadWalkStage, stage: &customers, f: u}
	case len(u.Cities) == 1:
		return leadPlan{walk: leadWalkCity, city: &u.Cities[0], f: u}
	case len(u.Stages) == 1:
		st := u.Stages[0].String()
		return leadPlan{walk: leadWalkStage, stage: &st, stageFromFilter: true, f: u}
	case created && onlySource(u, crmlead.SourceManual):
		return leadPlan{walk: leadWalkManual, f: u}
	case created && onlySource(u, crmlead.SourceImported):
		return leadPlan{walk: leadWalkImported, f: u}
	}
	return leadPlan{walk: leadWalkCompany, f: u}
}

func onlySource(f crmlead.ListFilter, s crmlead.Source) bool {
	return len(f.Sources) == 1 && f.Sources[0] == s
}

// leadFilterActive says, by the name the statements judge a filter under (leadlistsgen.Filters), whether a filter asks anything: the one table the
// reader's has_residual and the tests' oracle are held to, which a test holds to the generator's own list of names.
var leadFilterActive = map[string]func(crmlead.ListFilter) bool{
	"stages":              func(f crmlead.ListFilter) bool { return len(f.Stages) > 0 },
	"temperatures":        func(f crmlead.ListFilter) bool { return len(f.Temperatures) > 0 },
	"sources":             func(f crmlead.ListFilter) bool { return len(f.Sources) > 0 },
	"cities":              func(f crmlead.ListFilter) bool { return len(f.Cities) > 0 },
	"districts":           func(f crmlead.ListFilter) bool { return len(f.Districts) > 0 },
	"states":              func(f crmlead.ListFilter) bool { return len(f.States) > 0 },
	"pincodes":            func(f crmlead.ListFilter) bool { return len(f.Pincodes) > 0 },
	"business_types":      func(f crmlead.ListFilter) bool { return len(f.BusinessTypes) > 0 },
	"medicine_systems":    func(f crmlead.ListFilter) bool { return len(f.MedicineSystems) > 0 },
	"product_ranges":      func(f crmlead.ListFilter) bool { return len(f.ProductRanges) > 0 },
	"dosage_forms":        func(f crmlead.ListFilter) bool { return len(f.DosageForms) > 0 },
	"tags":                func(f crmlead.ListFilter) bool { return len(f.Tags) > 0 },
	"name":                func(f crmlead.ListFilter) bool { return strings.TrimSpace(f.NameQuery) != "" },
	"phone_exact":         func(f crmlead.ListFilter) bool { return f.PhoneExact != "" },
	"phone_prefix":        func(f crmlead.ListFilter) bool { return f.PhonePrefix != "" },
	"gstin":               func(f crmlead.ListFilter) bool { return strings.TrimSpace(f.GSTIN) != "" },
	"created":             func(f crmlead.ListFilter) bool { return rangeSet(f.Created) },
	"converted":           func(f crmlead.ListFilter) bool { return rangeSet(f.Converted) },
	"last_contacted":      func(f crmlead.ListFilter) bool { return rangeSet(f.LastContacted) },
	"not_contacted_since": func(f crmlead.ListFilter) bool { return f.NotContactedSince != nil },
	"follow_up":           func(f crmlead.ListFilter) bool { return rangeSet(f.FollowUp) },
	"no_follow_up":        func(f crmlead.ListFilter) bool { return f.NoFollowUp },
	"has_phone":           func(f crmlead.ListFilter) bool { return f.HasPhone },
	"has_gst":             func(f crmlead.ListFilter) bool { return f.HasGST },
	"has_drug_licence":    func(f crmlead.ListFilter) bool { return f.HasDrugLicence },
	"owner":               func(f crmlead.ListFilter) bool { return f.Owner.Restricted },
	"missing":             func(f crmlead.ListFilter) bool { return f.Missing != "" },
}

func rangeSet(r crmlead.TimeRange) bool { return r.From != nil || r.To != nil }

// served are the filters the plan's own walk serves (every row its index yields holds them): the owner for an assignee's or the pool's, one member's imported
// leads also the imported source, a city's walk the city, a stage's walk the stage the filter named, the imported source's walk the source. The manual
// slice serves none: its index holds the imported leads too, which the source filter judges.
func (p leadPlan) served() []string {
	switch p.walk {
	case leadWalkAssignee, leadWalkPool:
		return []string{"owner"}
	case leadWalkImportedMember:
		return []string{"owner", "sources"}
	case leadWalkImported:
		return []string{"sources"}
	case leadWalkCity:
		return []string{"cities"}
	case leadWalkStage:
		if p.stageFromFilter {
			return []string{"stages"}
		}
	}
	return nil
}

// hasResidual says whether the plan's walk, in the statement whose seek serves statementServed, judges a filter its index does not serve: a walk that does
// not stops at its page, since it keeps every entry it reads; one that does reads up to its share of the scan budget to find the page.
func (p leadPlan) hasResidual(statementServed []string) bool {
	for name, active := range leadFilterActive {
		if active(p.f) && !slices.Contains(statementServed, name) && !slices.Contains(p.served(), name) {
			return true
		}
	}
	return false
}

// args is the plan's arguments for the walk of limit rows (a page and its look-ahead row) with budget steps to spend.
func (p leadPlan) args(tid pgtype.UUID, limit, budget int, residual bool) (leadListArgs, error) {
	a, err := newLeadListArgs(tid, p.f, int32(limit)) //nolint:gosec // G115: at most 201
	if err != nil {
		return a, err
	}
	a.Walk, a.WalkMember, a.WalkCity, a.WalkStage = p.walk, p.member, p.city, p.stage
	a.ScanBudget, a.HasResidual = int32(budget), residual //nolint:gosec // G115: at most 1,000
	return a, nil
}

// segmentSkipped says whether a segment of the sort can hold no row of the filter: the leads with no last contact are not in a time range of it, the leads
// with a follow-up are not "none", and the ones with none are not in a range of it. Such a segment is not walked at all.
func segmentSkipped(sortKey string, s leadSegment, f crmlead.ListFilter) bool {
	switch strings.SplitN(sortKey, ":", 2)[0] {
	case "last_contacted":
		return s.nulls && rangeSet(f.LastContacted)
	case "next_follow_up":
		if s.nulls {
			return rangeSet(f.FollowUp)
		}
		return f.NoFollowUp
	}
	return false
}

// startSegment is the index of the segment a cursor stands in (a first page starts at the first): the null segment when the cursor says so, else the
// one with values. A cursor of a segment the filter skips starts at the first (a cursor is advisory for the same filters only).
func startSegment(segs []leadSegment, c pagination.Cursor) int {
	if c.ID == "" {
		return 0
	}
	return max(0, slices.IndexFunc(segs, func(s leadSegment) bool { return s.nulls == c.Null }))
}

// segmentStart is the cursor at the start of a segment, for a read that spent its budget before it began: the first-page bound of the sort's direction. The
// null segment's cursor is the id alone (Null); the value segment's carries a time that sorts before every lead (ascending) or after (descending), since a
// cursor of a keyed sort that is neither Null nor holds a value is refused (review I1). Only the sorts that have a null segment have a second segment, and
// they key on a time.
func segmentStart(s leadSegment, desc bool) pagination.Cursor {
	id := pagination.FirstPageIDAsc
	if desc {
		id = pagination.FirstPageID
	}
	c := pagination.Cursor{Null: s.nulls, ID: id}
	if !s.nulls {
		c.SortValue = firstPageValue(desc)
	}
	return c
}

// firstPageValue is the first-page time of a direction as a cursor may carry it: the descending bound is the shared sentinel, the ascending one the day after the
// zero time (the zero time itself reads as "no value").
func firstPageValue(desc bool) time.Time {
	if desc {
		return pagination.FirstPageTime(true)
	}
	return time.Date(1, time.January, 2, 0, 0, 0, 0, time.UTC)
}

// walkLeads runs the sort's segments in order and answers the keys of the matching leads in the sort's order, at most limit, and, when the walk spent
// its budget (or a plan stopped) before the page filled, the cursor to resume at. All the segments of a read share one scan budget.
func (r *CrmLeadRepository) walkLeads(ctx context.Context, q *db.Queries, tid pgtype.UUID, f crmlead.ListFilter, sort listquery.Sort, c pagination.Cursor, limit int) (keys []db.CrmCrmLead, resume *pagination.Cursor, err error) {
	ls, ok := leadSorts[sort.String()]
	if !ok {
		return nil, nil, fmt.Errorf("crm lead list: sort %q is not served", sort)
	}
	plans := leadPlans(f, sort.String())
	segs := slices.DeleteFunc(slices.Clone(ls.segments), func(s leadSegment) bool { return segmentSkipped(sort.String(), s, f) })
	if len(plans) == 0 || len(segs) == 0 {
		return nil, nil, nil
	}
	start := startSegment(segs, c)
	budget := pagination.ScanBudget
	for i := start; i < len(segs); i++ {
		if budget <= 0 {
			next := segmentStart(segs[i], sort.Desc())
			return keys, &next, nil // the budget is spent: the next segment is the next request's
		}
		got, stop, spent, err := walkSegment(ctx, q, tid, f, ls, segs[i], plans, sort.Desc(), c, i == start, limit-len(keys), budget)
		if err != nil {
			return nil, nil, err
		}
		keys = append(keys, got...)
		if len(keys) >= limit {
			return keys, nil, nil
		}
		if stop != nil {
			next := ls.cursor(*stop)
			return keys, &next, nil
		}
		budget -= spent
	}
	return keys, nil, nil
}

// walkSegment runs the plans' walks of one segment as the shared path says (one walk; a batch of exact ones; a batch sharing the budget; the company's
// walk with the whole filter) and merges them: the keys in the sort's order, at most limit, the key the merged read may only be trusted up to (the earliest
// a walk stopped at before the end of its index; nil when every walk reached its end) and the steps spent.
func walkSegment(ctx context.Context, q *db.Queries, tid pgtype.UUID, f crmlead.ListFilter, ls leadSort, seg leadSegment, plans []leadPlan, desc bool, c pagination.Cursor, inSeg bool, limit, budget int) (keys []db.CrmCrmLead, stop *db.CrmCrmLead, spent int, err error) {
	walker := leadWalkers[seg.statement]
	residual := func(p leadPlan) bool { return p.hasResidual(walker.served) }
	path := pagination.PathOfWalks(len(plans), slices.ContainsFunc(plans, residual), limit, budget)
	if path == pagination.WalkCompany {
		plans, path = []leadPlan{{walk: leadWalkCompany, f: f}}, pagination.WalkOne
	}
	share := pagination.WalkBudget(path, len(plans), budget)
	args := make([]leadListArgs, len(plans))
	for i, p := range plans {
		if args[i], err = p.args(tid, limit, share, residual(p)); err != nil {
			return nil, nil, 0, err
		}
		args[i].bind(desc, c, inSeg)
	}
	var stepsOf [][]leadStep
	if len(args) == 1 {
		var steps []leadStep
		steps, err = walker.run(ctx, q, args[0])
		stepsOf = [][]leadStep{steps}
	} else {
		stepsOf, err = walker.batch(ctx, q, args)
	}
	if err != nil {
		return nil, nil, 0, err
	}
	outcomes := make([]pagination.WalkOutcome[db.CrmCrmLead], 0, len(stepsOf))
	for _, steps := range stepsOf {
		rows := make([]pagination.WalkRow[db.CrmCrmLead], len(steps))
		for i, s := range steps {
			rows[i] = pagination.WalkRow[db.CrmCrmLead]{Key: stepKey(s), Matched: s.Matched, IsLast: s.IsLast, Scanned: s.Scanned, N: s.N}
		}
		if len(steps) > 0 {
			spent += int(steps[0].Scanned)
		}
		found, end := pagination.ResolveWalk(rows, limit, share)
		outcomes = append(outcomes, pagination.WalkOutcome[db.CrmCrmLead]{Keys: found, Stop: end})
	}
	keys, stop = pagination.MergeWalks(outcomes, ls.order, limit)
	return keys, stop, spent, nil
}
