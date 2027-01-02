package service

import (
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
)

// NewMemberHandover moves a leaver's tasks (ADR 0077), re-checking the receiver.
func NewMemberHandover(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours) *subscribers.MemberHandoverSubscriber {
	repo := adapters.NewWorkItemRepository(pool, tx)
	return subscribers.NewMemberHandoverSubscriber(command.NewMemberHandoverHandler(command.MemberHandoverDeps{
		Bulk: command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(repo, n.Members, time.Now), repo, newBatchID),
		Repo: repo, Reads: adapters.NewHandoverReadsPG(pool, tx), Perms: n.Perms, Team: n.Team,
		UoW: tx, Enqueuer: adapters.NewOutboxEnqueuer(), Now: time.Now,
	}))
}

// NewEventHandlers wires every event Tasks consumes; handover comes from [NewMemberHandover].
func NewEventHandlers(pool *pgxpool.Pool, tx *pg.Transactor, handover *subscribers.MemberHandoverSubscriber,
	members command.MembershipReader, logger *slog.Logger,
) []cqrs.EventHandler {
	repo := adapters.NewWorkItemRepository(pool, tx)
	// ADR 0076 W7: a reassigned lead's open tasks move with it (crm.lead_assigned.v1).
	leadAssigned := subscribers.NewLeadAssignedSubscriber(command.NewMoveLeadWorkItemsHandler(repo, adapters.NewLeadOwnershipPG(pool, tx), time.Now), logger)
	// A Section 138 bounce asks the member who recorded it for the demand notice; a served notice
	// opens the payment window (orders.cheque_bounced.v1, orders.cheque_notice_sent.v1).
	cheque := subscribers.NewChequeSubscriber(command.NewAutoCreateChequeFollowUpHandler(repo, time.Now, newWorkItemID),
		command.NewAutoCompleteBySourceHandler(repo, time.Now))
	series := subscribers.NewSeriesOccurredSubscriber(command.NewCreateWorkItemHandler(repo, members, time.Now, newWorkItemID),
		command.NewPauseDepartedSeriesHandler(adapters.NewTaskSeriesRepository(pool, tx), time.Now), logger)
	handlers := append(subscribers.Handlers(leadAssigned, handover), subscribers.ChequeHandlers(cheque)...)
	return append(handlers, subscribers.SeriesHandlers(series)...)
}
