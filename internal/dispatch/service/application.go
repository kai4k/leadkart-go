// Package service builds the Dispatch module: what the hosts run and what the component tests
// drive (ADR 0062). The host passes the neighbours' bridges, a test passes fakes.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// Neighbours is what Dispatch asks of the other modules.
type Neighbours struct {
	Numbers         query.NumberReader            // the order's display number
	Contacts        query.ContactReader           // the order's customer's name
	Customers       query.CustomerSearch          // the list's customer filter
	Addresses       command.CustomerAddressReader // goods leave only for a customer with an address and a pincode
	EwayRule        command.EwayRuleReader        // whether the company blocks a dispatch without an e-way bill
	BusinessDay     query.BusinessDayReader
	LeadTeam        query.TeamReader // a consignment note follows its order's lead scope (ADR 0076 N-9)
	LeadAssignments query.LeadSource
	OrderLeads      app.OrderLeadResolver
	Shipments       command.ShipmentReader
}

// NewApplication wires the Dispatch application over one pool and its transactor. The dispatch is a
// saga with the note as its initiator (design X4E §2): the request command records the note
// dispatching and nothing else; Orders and Inventory answer by event ([NewEventHandlers]).
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, n Neighbours) app.Application {
	repo := adapters.NewConsignmentNoteRepository(pool, tx)
	newAttemptID := func() string { return ids.NewV7().String() }
	// a note names its order and the order's customer, batched per read (RW2-2), and reads `stalled` on the clock
	noteReads := []query.Option{query.WithNames(n.Numbers, n.Contacts), query.WithStall(now, messaging.SagaStalled)}
	request := command.NewRequestDispatchHandler(repo, n.Addresses, n.EwayRule, newAttemptID, now, messaging.SagaStalled)

	return app.Application{
		LeadTeam:        n.LeadTeam,
		LeadAssignments: n.LeadAssignments,
		OrderLeads:      n.OrderLeads,
		Shipments:       n.Shipments,
		EwayRule:        n.EwayRule,
		BusinessDay:     n.BusinessDay,
		Commands: app.Commands{
			CreateConsignmentNote: newCreate(pool, tx, now),
			RequestDispatch:       request,
			BulkDispatch:          command.NewBulkDispatchHandler(request),
			MarkInTransit:         command.NewMarkInTransitHandler(repo, now),
			MarkDelivered:         command.NewMarkDeliveredHandler(repo, now),
			MarkFailed:            command.NewMarkFailedHandler(repo, now),
			RecordEwayBill:        command.NewRecordEwayBillHandler(repo, now),
			Redispatch:            command.NewRedispatchHandler(repo, n.Addresses, n.EwayRule, n.Shipments, now),
			AmendShipment:         command.NewAmendShipmentHandler(repo),
			CorrectStatus:         command.NewCorrectStatusHandler(repo, n.Shipments, now),
		},
		Queries: app.Queries{
			GetConsignmentNote:        query.NewGetConsignmentNoteHandler(repo, noteReads...),
			GetConsignmentNoteByOrder: query.NewGetConsignmentNoteByOrderHandler(repo, noteReads...),
			ListConsignmentNotes: query.NewListConsignmentNotesPageHandler(
				adapters.NewConsignmentNoteReader(pool, tx), n.LeadAssignments, n.LeadTeam, n.Customers, n.BusinessDay, noteReads...),
			DispatchRegister: query.NewDispatchRegisterHandler(
				adapters.NewConsignmentNoteReader(pool, tx), n.LeadAssignments, n.Numbers, n.Contacts, n.BusinessDay),
		},
	}
}

func newCreate(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time) command.CreateConsignmentNoteHandler {
	return command.NewCreateConsignmentNoteHandler(tx, adapters.NewConsignmentNoteRepository(pool, tx),
		adapters.NewOrderNotesLocker(pool), adapters.NewOrderReopenRepository(pool), adapters.NewOrderCancellationRepository(pool),
		now, func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) })
}
