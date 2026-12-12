package bridges

import (
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	identitysubscribers "github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
)

// HandoverSubscribers are the subscribers of a leaver's hand-over (ADR 0077) as the worker runs them:
// CRM and Tasks move the work (each re-checking the receiver through [WorkPermissions] and the reporting
// tree), and identity stores each module's result and emits the completion. The worker and the wired
// end-to-end test build them here, so the test proves the wiring the worker ships (LVR-I12).
type HandoverSubscribers struct {
	CRM     *crmsubscribers.MemberHandoverSubscriber
	Tasks   *taskssubscribers.MemberHandoverSubscriber
	Results *identitysubscribers.HandoverResults
}

// NewHandoverSubscribers wires them on one transactor (and the pool it wraps); tree is the shared
// reporting-tree reader.
func NewHandoverSubscribers(tx *pg.Transactor, tree *identityadapters.ReportingTreePG, log *slog.Logger) HandoverSubscribers {
	pool := tx.Pool()
	memberships := identityadapters.NewMembershipRepository(pool, tx)
	perms := WorkPermissions{Query: identityquery.NewMayWorkHandler(
		identityadapters.NewWorkMembers(memberships, permissions.NewResolver(memberships, identityadapters.NewRoleRepository(pool, tx), time.Now)))}
	newBatch := func() string { return ids.NewV7().String() }

	crmLeads := crmadapters.NewCrmLeadRepository(pool, tx)
	crmReminders := crmadapters.NewReminderRepository(pool, tx)
	assign := crmcommand.NewAssignLeadHandler(crmLeads, crmadapters.NewAssignmentHistoryRepository(pool, tx), crmReminders, tx, tree, time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	crm := crmsubscribers.NewMemberHandoverSubscriber(crmcommand.NewMemberHandoverHandler(crmcommand.MemberHandoverDeps{
		Bulk:  crmcommand.NewBulkAssignLeadsHandler(assign, crmLeads, tx, newBatch),
		Reads: crmadapters.NewHandoverReadsPG(pool, tx), Reminders: crmReminders, Perms: perms, Team: tree,
		UoW: tx, Enqueuer: crmadapters.NewOutboxEnqueuer(), Now: time.Now,
	}))

	tasksRepo := tasksadapters.NewWorkItemRepository(pool, tx)
	tasks := taskssubscribers.NewMemberHandoverSubscriber(taskscommand.NewMemberHandoverHandler(taskscommand.MemberHandoverDeps{
		Bulk: taskscommand.NewBulkReassignWorkItemsHandler(
			taskscommand.NewReassignWorkItemHandler(tasksRepo, TaskMembers{Query: identityquery.NewIsCurrentMemberHandler(tree)}, time.Now), tasksRepo, newBatch),
		Repo: tasksRepo, Reads: tasksadapters.NewHandoverReadsPG(pool, tx), Perms: perms, Team: tree,
		UoW: tx, Enqueuer: tasksadapters.NewOutboxEnqueuer(), Now: time.Now,
	}))

	store := identityadapters.NewMemberHandoverPG(pool, tx)
	results := identitysubscribers.NewHandoverResults(store, store, identityadapters.NewMemberNamesPG(pool, tx), identityadapters.NewOutboxEnqueuer(), tx, log)
	return HandoverSubscribers{CRM: crm, Tasks: tasks, Results: results}
}
