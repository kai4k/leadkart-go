// Package main (leadlistsgen) writes crm_lead_lists.sql (the lead list statements) and lead_list_args_gen.go (the
// mapping from leadListArgs to each statement's sqlc Params) from one filter block, one select list and a
// table of sorts. A filter is one edit here (plus its argument in lead_list_pg.go); a sort is one row of
// the table. Run it with `go generate ./internal/crm/adapters`; TestGeneratedFilesAreCurrent fails when
// either file differs from what this spec renders.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/leadkart/leadkart-go/internal/crm/adapters/listsqlgen"
)

// filterHead, nameArm and filterTail are the one filter block in three parts: the name prefix is the arm only the name sorts and the
// views carry (see sorts: every other sort reads the matches of a name search through the name sorts, in the adapter).
const filterHead = `
  AND  (sqlc.narg('stages')::text[] IS NULL
        OR (cardinality(sqlc.narg('stages')::text[]) = 1 AND stage = (sqlc.narg('stages')::text[])[1])
        OR (cardinality(sqlc.narg('stages')::text[]) > 1 AND stage = ANY(sqlc.narg('stages')::text[])))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  ((sqlc.arg('source_set')::bool AND sqlc.arg('want_imported')::bool AND NOT sqlc.arg('want_purchased')::bool AND NOT sqlc.arg('want_manual')::bool
         AND sqlc.arg('owner_restricted')::bool AND NOT sqlc.arg('owner_pool')::bool)
        OR NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL
        OR (cardinality(sqlc.narg('cities')::text[]) = 1 AND city_key = (sqlc.narg('cities')::text[])[1])
        OR (cardinality(sqlc.narg('cities')::text[]) > 1 AND city_key = ANY(sqlc.narg('cities')::text[])))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
`

const nameArm = `  AND  (sqlc.narg('name_prefix')::text IS NULL
        OR (contact_name_key >= lower(sqlc.narg('name_prefix')::text) AND contact_name_key < lower(sqlc.narg('name_prefix')::text) || chr(1114111)))
`

const filterTail = `  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR (sqlc.arg('source_set')::bool AND sqlc.arg('want_imported')::bool AND NOT sqlc.arg('want_purchased')::bool AND NOT sqlc.arg('want_manual')::bool
            AND NOT sqlc.arg('owner_pool')::bool AND imported_assignee_membership_id = sqlc.narg('owner_member')::uuid)
        OR (NOT (sqlc.arg('source_set')::bool AND sqlc.arg('want_imported')::bool AND NOT sqlc.arg('want_purchased')::bool AND NOT sqlc.arg('want_manual')::bool AND NOT sqlc.arg('owner_pool')::bool)
            AND (assignee_membership_id = sqlc.narg('owner_member')::uuid
                 OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))))
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
`

const filter = filterHead + nameArm + filterTail

// filterWithoutName is the filter of the sorts that carry no name prefix (every sort but the name sorts).
const filterWithoutName = filterHead + filterTail

const columns = `id, tenant_id, source_purchase_id, source_platform_lead_id,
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
       pending_note, pending_follow_up_at, import_kind, imported_assignee_membership_id`

// sorts is the table of offered sorts (the key part of a statement name, direction, order columns, and the
// nullable first column whose null rows are their own segment). The first is the default.
var sorts = []listsqlgen.Sort{
	{Key: "Created", Desc: true, Order: []string{"created_at", "id"}, Filter: filterWithoutName},
	{Key: "Created", Order: []string{"created_at", "id"}, Filter: filterWithoutName},
	{Key: "LastContacted", Desc: true, Order: []string{"last_contacted_at", "id"}, Nullable: "last_contacted_at", Filter: filterWithoutName},
	{Key: "LastContacted", Order: []string{"last_contacted_at", "id"}, Nullable: "last_contacted_at", Filter: filterWithoutName},
	{Key: "NextFollowUp", Order: []string{"next_follow_up_at", "id"}, Nullable: "next_follow_up_at", Filter: filterWithoutName},
	{Key: "Name", Order: []string{"contact_name_key", "id"}},
	{Key: "Name", Desc: true, Order: []string{"contact_name_key", "id"}},
	{Key: "Temperature", Desc: true, Order: []string{"temperature_rank", "created_at", "id"}, Filter: filterWithoutName},
}

// batchStatement is the one view whose ordinary statement fails its plan gate (TestBatchLeadsRead_UsesTheBatchIndex...):
// the optional `id IN (batch)` arm leaves the planner walking the company's created index and filtering, never
// starting from the batch's own rows. As a mandatory predicate it starts from idx_assignment_history_tenant_batch,
// reads those leads by key and sorts the batch: bounded by the batch, not the company.
var batchStatement = listsqlgen.Statement{
	Name: "ListBatchCrmLeadsPage",
	Doc:  "\"The book X left\" (ADR 0077): the leads one handover (or one bulk call) moved, newest first.",
	Where: []string{`id IN (SELECT h.lead_id FROM crm.assignment_history h
              WHERE h.tenant_id = sqlc.arg('tenant_id')::uuid AND h.batch_id = sqlc.arg('batch_id')::uuid)`},
	Order: []string{"created_at", "id"}, Desc: true,
}

// customerStatement serves ?missing= (a customer is a lead at stage converted). With `stage = 'converted'` a literal here,
// the planner reads idx_crm_leads_tenant_customers_created; through the ordinary statement it walks the company's
// created index and filters (TestCustomerLeadsRead_UsesItsPartialIndex... fails: reads idx_crm_leads_tenant_created).
var customerStatement = listsqlgen.Statement{
	Name:  "ListCustomerCrmLeadsPage",
	Doc:   "The customers (kind customer: a lead at stage converted) of ?missing=, through their own partial index.",
	Where: []string{"stage = 'converted'"},
	Order: []string{"created_at", "id"}, Desc: true,
}

// nameSearchStatement reads the leads a name search matches, in no order, the first page_size of them: the adapter asks for
// crmlead.MaxNameSearch+1, refuses a search that fills them, and orders the rest by the sort the client asked (pageNamed). The
// prefix is a mandatory range of the name index, so the read is a walk of that index (or the owner's own name index) under its
// LIMIT and sorts nothing: the plan gate holds it (TestLeadSorts_PlansReadTheirIndex, "filter name prefix").
var nameSearchStatement = listsqlgen.Statement{
	Name:   "ListCrmLeadsByNamePrefix",
	Doc:    "The leads a name search matches, in no order, at most page_size (the adapter orders them by the sort asked and refuses a search that fills the page).",
	Where:  []string{`contact_name_key >= lower(sqlc.narg('name_prefix')::text) AND contact_name_key < lower(sqlc.narg('name_prefix')::text) || chr(1114111)`},
	Filter: filterWithoutName, Unordered: true,
}

// importedMemberStatements read one member's imported leads (the imported source, one assignee) in created order as a walk: a plain
// index of (tenant, imported owner, created) has statistics, but the planner still prices a member from the company's average and may
// read the member's range and sort it whole, a Sort no LIMIT bounds. Walked one LIMIT 1 seek a step it reads at most a page whatever
// it estimates (TestImportedLeadsRead_*).
func importedMemberStatements() []listsqlgen.Statement {
	var out []listsqlgen.Statement
	for _, s := range []struct {
		name string
		desc bool
	}{{"ListImportedMemberCrmLeadsByCreatedDesc", true}, {"ListImportedMemberCrmLeadsByCreatedAsc", false}} {
		out = append(out, listsqlgen.Statement{
			Name:  s.name,
			Doc:   "One member's imported leads in created order, walked one LIMIT 1 seek of the member's index range a step.",
			Where: []string{"imported_assignee_membership_id = sqlc.narg('owner_member')::uuid"}, Filter: filterWithoutName,
			Order: []string{"created_at", "id"}, Desc: s.desc, Seek: true,
		})
	}
	return out
}

var spec = listsqlgen.Spec{
	Command: "go generate ./internal/crm/adapters",
	Banner: `The lead list statements (plan W3 lists 3). Every statement binds its keyset bound, the first page included
(pagination.FirstPage*), and the one filter block. The reader runs custom plans (JoinTxPgxTenantCustomPlans), so
the optional filters fold away per call and the planner proves the partial indexes (the pool, the manual slice,
the customers) on its own. A nullable sort walks two segments, each its own statement and index, the cursor's z
flag saying which. An assignee list (the caller's own book or its team's) runs the same statement once per
member, the owner arm naming that one member, and the adapter merges the pages: each read is bounded by the
member's own index range, never the company.`,
	Table: "crm.crm_leads", Columns: columns, Tenant: "tenant_id", Filter: filter,
	Cursor: map[string]string{
		"created_at":        "sqlc.arg('cursor_time')::timestamptz",
		"last_contacted_at": "sqlc.arg('cursor_time')::timestamptz",
		"next_follow_up_at": "sqlc.arg('cursor_time')::timestamptz",
		"contact_name_key":  "sqlc.arg('cursor_text')::text",
		"temperature_rank":  "sqlc.arg('cursor_num')::bigint",
		"id":                "sqlc.arg('cursor_id')::uuid",
	},
	Statements: slices.Concat(listsqlgen.Statements("ListCrmLeadsBy", sorts), []listsqlgen.Statement{batchStatement, customerStatement, nameSearchStatement}, importedMemberStatements()),
	Go:         listsqlgen.GoMapping{Package: "adapters", DBPath: "github.com/leadkart/leadkart-go/internal/crm/adapters/db", Args: "leadListArgs"},
}

func main() {
	sql, err := spec.SQL()
	if err != nil {
		fail(err)
	}
	args, err := spec.GoArgs()
	if err != nil {
		fail(err)
	}
	for path, body := range map[string][]byte{
		filepath.Join("sql", "crm_lead_lists.sql"): []byte(sql),
		"lead_list_args_gen.go":                    args,
	} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "leadlistsgen:", err)
	os.Exit(1)
}
