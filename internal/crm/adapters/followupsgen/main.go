// Package main (followupsgen) writes crm_follow_ups.sql (the follow-ups worklist statements) and
// follow_up_args_gen.go (the mapping from followUpArgs to each statement's sqlc Params) from one filter block,
// one select list and a table of sorts, with the same engine as the lead list (listsqlgen). A filter is one edit
// here (plus its argument in reminder_follow_ups_pg.go); a sort is one row of the table. Run it with
// `go generate ./internal/crm/adapters`; TestGeneratedFilesAreCurrent fails when either file differs from what
// this spec renders.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/leadkart/leadkart-go/internal/crm/adapters/listsqlgen"
)

// filter is the one filter block of every statement. `state = 'pending'` is a literal so the pending partial
// indexes are proved. A caller's lead scope (ADR 0076 V6: a reminder is visible exactly when its lead is) is one
// more clause per owner group, below: the members' leads and the pool each read on their own.
const filter = `
  AND  state = 'pending'
  AND  (sqlc.narg('owner')::uuid IS NULL OR assigned_to_membership_id = sqlc.narg('owner')::uuid)
  AND  (sqlc.narg('mine')::uuid IS NULL
        OR assigned_to_membership_id = sqlc.narg('mine')::uuid OR responsible_membership_id = sqlc.narg('mine')::uuid)
  AND  (sqlc.narg('types')::text[] IS NULL OR type = ANY(sqlc.narg('types')::text[]))
  AND  (sqlc.narg('lead_ids')::uuid[] IS NULL OR lead_id = ANY(sqlc.narg('lead_ids')::uuid[]))
  AND  (sqlc.narg('due_from')::timestamptz IS NULL OR due_at >= sqlc.narg('due_from')::timestamptz)
  AND  (sqlc.narg('due_to')::timestamptz IS NULL OR due_at < sqlc.narg('due_to')::timestamptz)
`

// membersFilter is [filter] for the leads of named members: a plain `lead_id IN (sub-select)`, which the planner
// pulls up into a join that starts from the (few) leads of the members.
const membersFilter = filter + `  AND  lead_id IN (
            SELECT l.id FROM crm.crm_leads l
            WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid
              AND  l.assignee_membership_id = ANY(sqlc.arg('lead_assignees')::uuid[]))
`

// poolFilter is [filter] for the leads nobody owns: the company's pending reminders walked in due order, each
// kept when its lead is in the pool, so the read stops at the page (the pool is a share of the company, not a few).
const poolFilter = filter + `  AND  lead_id IN (
            SELECT l.id FROM crm.crm_leads l
            WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid
              AND  l.assignee_membership_id IS NULL)
`

const columns = `id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id, due_notified_at`

// sorts is the table of offered sorts. The first is the default.
var sorts = []listsqlgen.Sort{
	{Key: "Due", Order: []string{"due_at", "id"}},
	{Key: "Due", Desc: true, Order: []string{"due_at", "id"}},
}

var spec = listsqlgen.Spec{
	Command: "go generate ./internal/crm/adapters",
	Banner: `The follow-ups worklist statements (plan W3 lists 3, Task 4): the pending reminders in due order, either way.
The reader runs custom plans (JoinTxPgxTenantCustomPlans), so the optional filters fold away per call. A list
that names several owners runs the statement once per owner (the owner arm naming that one member, through
idx_crm_reminders_pending_assignee_due) and the adapter merges the pages; the company read walks
idx_crm_reminders_tenant_pending_due. A caller with a lead scope reads the ListScoped twins: the scope's leads
first, then their pending reminders (idx_crm_reminders_tenant_lead_due), sorted outside a MATERIALIZED expression;
the pool (leads nobody owns) is its own ListPool twin, walked in due order. The adapter merges the arms.`,
	Table: "crm.reminders", Columns: columns, Tenant: "tenant_id", Filter: filter,
	Cursor: map[string]string{
		"due_at": "sqlc.arg('cursor_time')::timestamptz",
		"id":     "sqlc.arg('cursor_id')::uuid",
	},
	Statements: slices.Concat(listsqlgen.Statements("ListFollowUpsBy", sorts), scoped(), pool()),
	Go:         listsqlgen.GoMapping{Package: "adapters", DBPath: "github.com/leadkart/leadkart-go/internal/crm/adapters/db", Args: "followUpArgs"},
}

// scoped is the twin of each statement for a caller with a lead scope: fenced, so it starts from the scope's leads
// and their pending reminders (idx_crm_reminders_tenant_lead_due), never from the company's pending set.
func scoped() []listsqlgen.Statement {
	out := listsqlgen.Statements("ListScopedFollowUpsBy", sorts)
	for i := range out {
		out[i].Fenced = true
		out[i].Filter = membersFilter
		out[i].Doc += " For a caller with a lead scope: the scope's leads first, then their pending reminders, sorted here (a scope's pending set is few)."
	}
	return out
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
		filepath.Join("sql", "crm_follow_ups.sql"): []byte(sql),
		"follow_up_args_gen.go":                    args,
	} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "followupsgen:", err)
	os.Exit(1)
}

// pool is the twin for the leads nobody owns: not fenced, so the read walks the company's pending reminders in
// due order and stops at the page.
func pool() []listsqlgen.Statement {
	out := listsqlgen.Statements("ListPoolFollowUpsBy", sorts)
	for i := range out {
		out[i].Filter = poolFilter
		out[i].Doc += " For the leads nobody owns: the company's pending reminders in due order, each kept when its lead is in the pool."
	}
	return out
}
