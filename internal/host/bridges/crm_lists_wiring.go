package bridges

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// NewCrmLists builds the lead list, the follow-ups worklist and the reports, for the worker that writes their export files; only
// those queries and what its parser reads are set.
func NewCrmLists(tx *pg.Transactor, now func() time.Time, tree interface {
	crmquery.TeamReader
	crmapp.MemberDirectory
}) crmapp.Application {
	pool := tx.Pool()
	directory := crmadapters.NewLeadDirectory(pool, tx)
	business := CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)}
	return crmapp.Application{
		LeadTeam:  tree,
		Directory: tree,
		Queries: crmapp.Queries{
			Reports:       crmquery.NewReports(crmadapters.NewReportReader(pool, tx), NewMemberNames(tx), business),
			ListLeads:     crmquery.NewListLeadsHandler(crmadapters.NewCrmLeadRepository(pool, tx), tree, business, now),
			ListFollowUps: crmquery.NewListFollowUpsHandler(crmadapters.NewReminderRepository(pool, tx), directory, directory, tree, business, now),
		},
	}
}
