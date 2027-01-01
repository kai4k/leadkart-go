//go:build integration

package hosttest

import (
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host"
)

// newDistributionHandlers are the worker's three distribution subscribers on pool, as wireCrm registers them.
func newDistributionHandlers(pool *pgxpool.Pool) []cqrs.EventHandler {
	tx := pg.NewTransactor(pool)
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	rules := crmadapters.NewDistributionRepository(pool, tx)
	reminders := crmadapters.NewReminderRepository(pool, tx)
	assign := crmcommand.NewAssignLeadHandler(leads, crmadapters.NewAssignmentHistoryRepository(pool, tx), reminders, tx, host.NewProductionHierarchyReader(tx), time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	create := crmcommand.NewCreateReminderHandler(leads, reminders, tx, time.Now, func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) })
	route := crmcommand.NewRouteLeadHandler(tx, rules, rules, rules, rules, crmadapters.NewOutboxEnqueuer(), time.Now)
	return crmsubscribers.DistributionHandlers(
		crmsubscribers.NewRouteRegisteredLeadsSubscriber(route),
		crmsubscribers.NewAssignRoutedLeadSubscriber(crmcommand.NewAssignRoutedLeadHandler(assign, rules, route)),
		crmsubscribers.NewFirstCallReminderSubscriber(crmcommand.NewCreateFirstCallReminderHandler(rules, rules, rules, create, crmcommand.FirstCallReminderID)))
}
