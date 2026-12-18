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
// indexes are proved. "My reminders" is two reads, not one OR: the ones assigned to the member (mine_assigned) and the ones held
// for them while their assignee has left (mine_held), each one seek in due order on its own partial index, merged by the adapter
// (an OR of the two would sort the member's whole book). A caller's lead scope (ADR 0076 V6: a reminder is visible exactly when its lead is) reads
// one seek per lead owner, below (the owner projected onto the reminder), and is checked again on the lead itself.
const filter = `
  AND  state = 'pending'
  AND  (sqlc.narg('owner')::uuid IS NULL OR assigned_to_membership_id = sqlc.narg('owner')::uuid)
  AND  (sqlc.narg('mine_assigned')::uuid IS NULL OR assigned_to_membership_id = sqlc.narg('mine_assigned')::uuid)
  AND  (sqlc.narg('mine_held')::uuid IS NULL OR responsible_membership_id = sqlc.narg('mine_held')::uuid)
  AND  (sqlc.narg('types')::text[] IS NULL OR type = ANY(sqlc.narg('types')::text[]))
  AND  (sqlc.narg('lead')::uuid IS NULL OR lead_id = sqlc.narg('lead')::uuid)
  AND  (sqlc.narg('due_from')::timestamptz IS NULL OR due_at >= sqlc.narg('due_from')::timestamptz)
  AND  (sqlc.narg('due_to')::timestamptz IS NULL OR due_at < sqlc.narg('due_to')::timestamptz)
`

// ownedFilter is [filter] for the pending reminders whose lead one member owns: the lead's owner is projected onto the
// reminder (lead_owner_membership_id), so the read is one seek on idx_crm_reminders_owner_pending_due, in due order, and
// stops at the page.
const ownedFilter = filter + `  AND  lead_owner_membership_id = sqlc.arg('lead_owner')::uuid
`

// poolFilter is [filter] for the leads nobody owns (lead_owner_membership_id IS NULL): one seek on
// idx_crm_reminders_pool_pending_due, in due order, stopping at the page.
const poolFilter = filter + `  AND  lead_owner_membership_id IS NULL
`

// leadsFilter is [filter] for a search that found many leads: the named owners (any of them) are a residual of the one seek over the leads, not a
// seek each (an owner and a lead multiplied is hundreds of statements).
const leadsFilter = filter + `  AND  (sqlc.narg('owners')::uuid[] IS NULL OR assigned_to_membership_id = ANY(sqlc.narg('owners')::uuid[]))
`

const columns = `id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id`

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
idx_crm_reminders_tenant_pending_due. A caller with a lead scope reads one lead owner at a time (the ListOwned twins, one seek
each on idx_crm_reminders_owner_pending_due) and the pool (the ListPool twins, one seek on idx_crm_reminders_pool_pending_due):
the owner of a reminder's lead is projected onto the reminder. The adapter merges the units by due time and id, then checks the
page's leads against the caller's real scope by primary key.`,
	Table: "crm.reminders", Columns: columns, Tenant: "tenant_id", Filter: filter,
	Cursor: map[string]string{
		"due_at": "sqlc.arg('cursor_time')::timestamptz",
		"id":     "sqlc.arg('cursor_id')::uuid",
	},
	Statements: slices.Concat(listsqlgen.Statements("ListFollowUpsBy", sorts), owned(), pool(), leads()),
	Go:         listsqlgen.GoMapping{Package: "adapters", DBPath: "github.com/leadkart/leadkart-go/internal/crm/adapters/db", Args: "followUpArgs"},
}

// owned is the twin of each statement for the pending reminders whose lead one member owns.
func owned() []listsqlgen.Statement {
	out := listsqlgen.Statements("ListOwnedFollowUpsBy", sorts)
	for i := range out {
		out[i].Filter = ownedFilter
		out[i].Doc += " For the leads one member owns: one seek on the projected lead owner, in due order."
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

// leads is the twin for a search that found more leads than a seek each is worth: one read of the pending reminders of all of them, the
// lead index's range of each (lead_id = ANY), sorted in due order under the page's limit. The sort sees only those leads' own reminders, which
// the cap on the leads a search may name bounds (query.MaxSearchedLeads).
func leads() []listsqlgen.Statement {
	out := listsqlgen.Statements("ListLeadsFollowUpsBy", sorts)
	for i := range out {
		out[i].Filter = leadsFilter
		out[i].Where = []string{"lead_id = ANY(sqlc.arg('seek_leads')::uuid[])"}
		out[i].Doc += " For a search that found many leads: their reminders in one read."
	}
	return out
}

// pool is the twin for the leads nobody owns (lead_owner_membership_id IS NULL): one seek on the pool's partial index,
// in due order, stopping at the page.
func pool() []listsqlgen.Statement {
	out := listsqlgen.Statements("ListPoolFollowUpsBy", sorts)
	for i := range out {
		out[i].Filter = poolFilter
		out[i].Doc += " For the leads nobody owns: one seek on the pool's partial index, in due order."
	}
	return out
}
