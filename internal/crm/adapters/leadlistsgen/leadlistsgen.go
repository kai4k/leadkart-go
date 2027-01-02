// Package leadlistsgen renders the lead list statements (sql/crm_lead_lists.sql), the mapping from the reader's arguments to each statement's sqlc
// Params (lead_list_args_gen.go) and the table of the reader's walkers (lead_walks_gen.go) from one list of named filters and a table of sorts.
//
// The list is read as walks under the LIST SCAN BUDGET (ADR 0089; internal/common/listsqlgen.WalkSet): one walk statement per sort (and per null
// segment of a nullable sort) and direction, whose `walk` selector names the index it seeks: the company's, one assignee's, the pool's, one city's, one
// stage's, the manual slice, the imported source or one member's imported leads. Every filter the walk's index does not serve is a residual of it,
// named here so the reader's has_residual and the tests' oracle are held to this list: a filter added below is a filter the reader must answer for.
// The one statement that is not a walk is the handover batch (a read bounded by the batch's own leads).
package leadlistsgen

import (
	"bytes"
	"fmt"
	"go/format"
	"slices"
	"strings"
	"text/template"

	"github.com/leadkart/leadkart-go/internal/common/listsqlgen"
)

// Filter is one residual filter of the list: its name (the one the reader and the tests know it by) and its boolean expression over a step's columns.
type Filter struct{ Name, SQL string }

// Filters are every filter of the list, in the order the statements judge them. A filter is a residual of a walk unless the walk's index or the
// statement's own key range serves it (see [Served]).
var Filters = []Filter{
	{"stages", `(sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))`},
	{"temperatures", `(sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))`},
	{"sources", `(NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))`},
	{"cities", `(sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))`},
	{"districts", `(sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))`},
	{"states", `(sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))`},
	{"pincodes", `(sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))`},
	{"business_types", `(sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))`},
	{"medicine_systems", `(sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))`},
	{"product_ranges", `(sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])`},
	{"dosage_forms", `(sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])`},
	{"tags", `(sqlc.narg('tags')::text[] IS NULL OR tags && sqlc.narg('tags')::text[])`},
	{"name", nameRange},
	{"phone_exact", `(sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)`},
	{"phone_prefix", `(sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))`},
	{"gstin", `(sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)`},
	{"created", createdRange},
	{"converted", `(sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)`},
	{"last_contacted", lastContactedRange},
	{"not_contacted_since", notContactedSince},
	{"follow_up", followUpRange},
	{"no_follow_up", `(NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)`},
	{"has_phone", `(NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)`},
	{"has_gst", `(NOT sqlc.arg('has_gst_flag')::bool OR has_gst)`},
	{"has_drug_licence", `(NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)`},
	{"owner", `(NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.narg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))`},
	{"missing", `CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END`},
}

// FilterNames are the names of [Filters], in order.
func FilterNames() []string {
	out := make([]string, len(Filters))
	for i, f := range Filters {
		out[i] = f.Name
	}
	return out
}

// The key ranges a statement serves in its own seek (the filter is then no residual of it).
const (
	nameRange = `(sqlc.narg('name_prefix')::text IS NULL
        OR (contact_name_key >= lower(sqlc.narg('name_prefix')::text) AND contact_name_key < lower(sqlc.narg('name_prefix')::text) || chr(1114111)))`
	createdRange = `(sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)`
	lastContactedRange = `(sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)`
	// notContactedSince keeps the leads never contacted too: in the value segment (every lead has a time) it is a range of the key, in the null segment it holds for all
	notContactedSince = `(sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)`
	notContactedSinceKey = `(sqlc.narg('not_contacted_since')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)`
	followUpRange        = `(sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)`
)

// columns are what a step reads: the keys of every sort, the id, and the columns the residuals judge. The rows of the page are read by id afterwards.
const stepColumns = "id, created_at, last_contacted_at, next_follow_up_at, contact_name_key, temperature_rank, stage, temperature, source_purchase_id, import_id, " +
	"city_key, district, state_code, pincode, business_type, medicine_system, product_ranges, dosage_forms, tags, phone_key, phone_e164, gstin_key, converted_at, " +
	"has_gst, has_drug_licence, assignee_membership_id, address_line1"

// modelColumns are the columns of a lead as the sqlc model has them, in order (the page's rows by id, and the handover batch).
const modelColumns = `id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank,
       pending_note, pending_follow_up_at, import_kind, imported_assignee_membership_id, lost_reason_code,
       channel, campaign, merged_into_id, merged_at, converted_from_stage, conversion_undo_requested_at, conversion_undo_failed_reason,
       contacted_at, interested_at, negotiation_at, tags, custom_fields`

// The walk selector: which index a step seeks, folded to its equality under the custom plans the reader runs.
const (
	walkSeek = `tenant_id = sqlc.arg('tenant_id')::uuid
             AND    stage <> 'merged'
             AND    (sqlc.arg('walk')::text <> 'assignee' OR assignee_membership_id = sqlc.narg('walk_member')::uuid)
             AND    (sqlc.arg('walk')::text <> 'pool' OR assignee_membership_id IS NULL)
             AND    (sqlc.arg('walk')::text <> 'city' OR city_key = sqlc.narg('walk_city')::text)
             AND    (sqlc.arg('walk')::text <> 'stage' OR stage = sqlc.narg('walk_stage')::text)`
	// createdWalks are the walks only the created sort has an index for: the manual slice, the imported source and one member's imported leads.
	createdWalks = `
             AND    (sqlc.arg('walk')::text <> 'manual' OR source_purchase_id IS NULL)
             AND    (sqlc.arg('walk')::text <> 'imported' OR import_id IS NOT NULL)
             AND    (sqlc.arg('walk')::text <> 'imported_member' OR imported_assignee_membership_id = sqlc.narg('walk_member')::uuid)`
)

// sortSpec is one offered sort: its statement, key, the key ranges its seek serves and, for a nullable sort, the column whose null rows are a segment.
type sortSpec struct {
	name     string // the statement's name after WalkCrmLeadsBy
	doc      string
	desc     bool
	key      listsqlgen.WalkKey   // a single key
	keys     []listsqlgen.WalkKey // or a composite one
	seek     string               // beyond the walk selector: the key's range
	served   []string             // the filters the seek serves
	created  bool                 // has the walks only the created sort has an index for
	nullable string               // the column whose null rows are their own segment ("" = none)
	// nullsName and nullsServed describe the null segment: its statement and the filters that hold for every row of it
	nullsName   string
	nullsServed []string
}

var (
	timeKey = func(col string) listsqlgen.WalkKey {
		return listsqlgen.WalkKey{Name: col, Param: "sqlc.arg('cursor_time')::timestamptz"}
	}
	sortSpecs = []sortSpec{
		{name: "CreatedDesc", doc: "Sort created:desc.", desc: true, key: timeKey("created_at"), seek: createdRange, served: []string{"created"}, created: true},
		{name: "CreatedAsc", doc: "Sort created:asc.", key: timeKey("created_at"), seek: createdRange, served: []string{"created"}, created: true},
		{name: "LastContactedDesc", doc: "Sort last_contacted:desc, the leads that have been contacted.", desc: true, key: timeKey("last_contacted_at"),
			seek: lastContactedRange + "\n  AND  " + notContactedSinceKey, served: []string{"last_contacted", "not_contacted_since"},
			nullable: "last_contacted_at", nullsName: "WalkCrmLeadsByLastContactedNullsDesc", nullsServed: []string{"not_contacted_since"}},
		{name: "LastContactedAsc", doc: "Sort last_contacted:asc, the leads that have been contacted (the never contacted come first: see its null segment).", key: timeKey("last_contacted_at"),
			seek: lastContactedRange + "\n  AND  " + notContactedSinceKey, served: []string{"last_contacted", "not_contacted_since"},
			nullable: "last_contacted_at", nullsName: "WalkCrmLeadsByLastContactedNullsAsc", nullsServed: []string{"not_contacted_since"}},
		{name: "NextFollowUpAsc", doc: "Sort next_follow_up:asc, the leads with a follow-up.", key: timeKey("next_follow_up_at"), seek: followUpRange, served: []string{"follow_up"},
			nullable: "next_follow_up_at", nullsName: "WalkCrmLeadsByNextFollowUpNullsAsc", nullsServed: []string{"no_follow_up"}},
		{name: "NameAsc", doc: "Sort name:asc.", key: listsqlgen.WalkKey{Name: "contact_name_key", Param: "sqlc.arg('cursor_text')::text"}, seek: nameRange, served: []string{"name"}},
		{name: "NameDesc", doc: "Sort name:desc.", desc: true, key: listsqlgen.WalkKey{Name: "contact_name_key", Param: "sqlc.arg('cursor_text')::text"}, seek: nameRange, served: []string{"name"}},
		{name: "TemperatureDesc", doc: "Sort temperature:desc (hottest first, newest first within a rank).", desc: true,
			keys: []listsqlgen.WalkKey{{Name: "temperature_rank", Param: "sqlc.arg('cursor_num')::bigint"}, timeKey("created_at")}},
	}
)

// StatementPrefix is the name of every walk statement before its sort.
const StatementPrefix = "WalkCrmLeadsBy"

// residualsOf are the filters of the list less the ones a statement serves, ANDed one per line as the walk template wants them.
func residualsOf(served []string) []string {
	var out []string
	for _, f := range Filters {
		if !slices.Contains(served, f.Name) {
			out = append(out, f.SQL)
		}
	}
	return out
}

// walkStatements are the list's walks and the filters each one's seek serves (by statement name).
func walkStatements() ([]listsqlgen.WalkStatement, map[string][]string, error) {
	var out []listsqlgen.WalkStatement
	served := map[string][]string{}
	for _, s := range sortSpecs {
		seek := walkSeek
		if s.created {
			seek += createdWalks
		}
		st := listsqlgen.WalkStatement{Name: StatementPrefix + s.name, Doc: s.doc, Desc: s.desc, Seek: seek, Residuals: residualsOf(s.served)}
		inSeek := func(st listsqlgen.WalkStatement) listsqlgen.WalkStatement {
			if s.seek != "" {
				st.Seek += "\n             AND    " + s.seek
			}
			return st
		}
		if len(s.keys) > 0 {
			st.Keys = s.keys
		} else {
			st.Key, st.KeyParam = s.key.Name, s.key.Param
		}
		if s.nullable == "" {
			out = append(out, inSeek(st))
			served[st.Name] = s.served
			continue
		}
		withValue, nulls, err := listsqlgen.NullSegments(st, s.nullable, s.nullsName)
		if err != nil {
			return nil, nil, err
		}
		// the key's range is the value segment's seek only; a null row holds none of it (the filters are residuals of the null segment, which no row
		// passes: the reader skips the segment under them), and some filters hold for every row of it
		withValue = inSeek(withValue)
		nulls.Doc = "The null segment of " + s.name + ": the leads with no " + s.nullable + ", by the rest of the key; the cursor's null flag says the walk is here."
		nulls.Residuals = residualsOf(s.nullsServed)
		out = append(out, withValue, nulls)
		served[withValue.Name], served[nulls.Name] = s.served, s.nullsServed
	}
	return out, served, nil
}

// servedOf are the filters the seek of the named walk statement serves (its key's range, the prefix of a name sort): they are no residual of it.
func servedOf(statement string) []string {
	_, served, err := walkStatements()
	if err != nil {
		panic(err)
	}
	return served[statement]
}

// statementNames are the names of the walk statements, in order.
func statementNames() []string {
	sts, _, err := walkStatements()
	if err != nil {
		panic(err)
	}
	out := make([]string, len(sts))
	for i, st := range sts {
		out[i] = st.Name
	}
	return out
}

// Statement answers the walk statement of that name.
func Statement(name string) (listsqlgen.WalkStatement, bool) {
	sts, _, err := walkStatements()
	if err != nil {
		panic(err)
	}
	for _, st := range sts {
		if st.Name == name {
			return st, true
		}
	}
	return listsqlgen.WalkStatement{}, false
}

// filterBlock is every filter as the AND lines of a statement that is not a walk (the handover batch).
func filterBlock() string {
	var b strings.Builder
	for _, f := range Filters {
		b.WriteString("  AND  " + f.SQL + "\n")
	}
	return b.String()
}

// batchStatement is the one view that is not a walk: "the book X left" (ADR 0077), the leads one handover (or one bulk call) moved, newest first. It
// starts from idx_assignment_history_tenant_batch, reads those leads by key and sorts the batch: bounded by the batch's own leads, not the company
// (TestBatchLeadsRead_UsesTheBatchIndex... holds it); as an arm of a walk it would leave the planner walking the company's created index.
var batchStatement = listsqlgen.Statement{
	Name: "ListBatchCrmLeadsPage",
	Doc:  "\"The book X left\" (ADR 0077): the leads one handover (or one bulk call) moved, newest first.",
	Where: []string{`id IN (SELECT h.lead_id FROM crm.assignment_history h
              WHERE h.tenant_id = sqlc.arg('tenant_id')::uuid AND h.batch_id = sqlc.arg('batch_id')::uuid)`},
	Order: []string{"created_at", "id"}, Desc: true,
}

// countStatements count the list up to a cap for its export (ADR 0094): the walks' filter block, the batch view's set.
var countStatements = []listsqlgen.Statement{
	{Name: "CountLeadsCapped", Doc: "The matches of the list's filters, counted up to row_cap.", Count: true},
	{Name: "CountBatchLeadsCapped", Doc: "The same within one handover batch.", Where: batchStatement.Where, Count: true},
}

// spec is the list as listsqlgen renders it.
func spec() (listsqlgen.Spec, error) {
	walks, _, err := walkStatements()
	if err != nil {
		return listsqlgen.Spec{}, err
	}
	return listsqlgen.Spec{
		Command: "go generate ./internal/crm/adapters",
		Banner: `The lead list statements (plan W3 lists 3; LF-SB-3). Every list read is a walk under the LIST SCAN BUDGET (ADR 0089): a recursive
LIMIT 1 seek of the index the statement's walk selector names, the keyset in the seek, every filter the index does not serve a residual of the row
it returns, at most scan_budget steps (page_size when nothing is a residual). The reader runs custom plans (JoinTxPgxTenantCustomPlans), so the
selector folds to the equality of one index per call. A nullable sort walks two segments, each its own statement and index, the cursor's null flag
saying which. The handover batch is the one statement that is not a walk.`,
		Table: "crm.crm_leads", Columns: modelColumns, Tenant: "tenant_id", Filter: "\n" + filterBlock(),
		Cursor: map[string]string{
			"created_at": "sqlc.arg('cursor_time')::timestamptz",
			"id":         "sqlc.arg('cursor_id')::uuid",
		},
		Statements: append([]listsqlgen.Statement{batchStatement}, countStatements...),
		Walks:      listsqlgen.WalkSet{Table: "crm.crm_leads", Columns: strings.Split(stepColumns, ", "), Statements: walks},
		Go:         listsqlgen.GoMapping{Package: "adapters", DBPath: "github.com/leadkart/leadkart-go/internal/crm/adapters/db", Args: "leadListArgs"},
	}, nil
}

// SQL is the statements file.
func SQL() (string, error) {
	s, err := spec()
	if err != nil {
		return "", err
	}
	return s.SQL()
}

// GoArgs is the mapping file.
func GoArgs() ([]byte, error) {
	s, err := spec()
	if err != nil {
		return nil, err
	}
	return s.GoArgs()
}

// GoWalkers is the table of the reader's walkers: each walk statement's single and batched run, and the filters its seek serves.
func GoWalkers() ([]byte, error) {
	sts, served, err := walkStatements()
	if err != nil {
		return nil, err
	}
	type walker struct {
		Name   string
		Served []string
	}
	ws := make([]walker, len(sts))
	for i, st := range sts {
		ws[i] = walker{Name: st.Name, Served: served[st.Name]}
	}
	var out bytes.Buffer
	if err := template.Must(template.New("walkers").Parse(walkersTmpl)).Execute(&out, ws); err != nil {
		return nil, err
	}
	src, err := format.Source(out.Bytes())
	if err != nil {
		return nil, fmt.Errorf("leadlistsgen: format walkers: %w", err)
	}
	return src, nil
}

const walkersTmpl = `// Code generated by go generate ./internal/crm/adapters; DO NOT EDIT.

package adapters

import "github.com/leadkart/leadkart-go/internal/crm/adapters/db"

// leadStep is one step of a lead walk: every walk statement answers the same columns, so one row type stands for them all.
type leadStep = db.{{(index . 0).Name}}Row

// leadServed is, by walk statement, the filters its own seek serves (they are no residual of it). The table of the walkers that run the statements is
// written by hand (lead_walk_table_pg.go): the dead-query gate counts only hand-written callers.
var leadServed = map[string][]string{
{{range .}}	"{{.Name}}": {{if .Served}}{ {{range $i, $s := .Served}}{{if $i}}, {{end}}"{{$s}}"{{end}} }{{else}}nil{{end}},
{{end}}}
`
