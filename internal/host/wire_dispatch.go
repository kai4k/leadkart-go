// wire_dispatch.go — the composition root of the Dispatch module (ADR 0063, design X4E §2).

package host

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"

	"github.com/leadkart/leadkart-go/internal/host/bridges"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"

	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"

	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// WireDispatch wires the Dispatch module per ADR 0063 (BRD §6.6). It shares the pool + transactor. The
// dispatch is a saga with the note as its initiator (design X4E §2): the request command records the note
// dispatching and nothing else (Orders and Inventory answer by event, wired in the worker), and the status
// transitions use the repository's own UpdateByID tx. The stall rule is [messaging.SagaStalled].
func WireDispatch(deps Deps) dispatchapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	repo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	newID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	newAttemptID := func() string { return ids.NewV7().String() }
	// a note names its order (Orders' number) and the order's customer (CRM's name), batched per read (RW2-2),
	// and reads `stalled` on the injected clock
	noteReads := []dispatchquery.Option{
		dispatchquery.WithNames(ordersadapters.NewOrderNumbers(pool, tx), crmadapters.NewLeadDirectory(pool, tx)),
		dispatchquery.WithStall(now, messaging.SagaStalled),
	}
	// goods leave only for a customer with an address and a pincode (CRM's query, read before the note's own tx)
	customerAddress := bridges.CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(crmadapters.NewLeadDirectory(pool, tx))}

	// whether the company blocks a dispatch over ₹50,000 without an e-way bill (Orders' policy replica)
	ewayRule := bridges.DispatchEwayRule{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)}

	request := dispatchcommand.NewRequestDispatchHandler(repo, customerAddress, ewayRule, newAttemptID, now, messaging.SagaStalled)

	return dispatchapp.Application{
		// a consignment note follows its order's lead scope (ADR 0076 N-9)
		LeadTeam:        NewProductionHierarchyReader(tx),
		LeadAssignments: bridges.NewLeadAssignments(tx),
		OrderLeads:      bridges.NewOrderLeads(tx),
		EwayRule:        ewayRule,
		Commands: dispatchapp.Commands{
			CreateConsignmentNote: dispatchcommand.NewCreateConsignmentNoteHandler(tx, repo, dispatchadapters.NewOrderNotesLocker(pool),
				dispatchadapters.NewOrderReopenRepository(pool), dispatchadapters.NewOrderCancellationRepository(pool), now, newID),
			RequestDispatch: request,
			BulkDispatch:    dispatchcommand.NewBulkDispatchHandler(request),
			MarkInTransit:   dispatchcommand.NewMarkInTransitHandler(repo, now),
			MarkDelivered:   dispatchcommand.NewMarkDeliveredHandler(repo, now),
			MarkFailed:      dispatchcommand.NewMarkFailedHandler(repo, now),
			RecordEwayBill:  dispatchcommand.NewRecordEwayBillHandler(repo, now),
		},
		Queries: dispatchapp.Queries{
			GetConsignmentNote:        dispatchquery.NewGetConsignmentNoteHandler(repo, noteReads...),
			GetConsignmentNoteByOrder: dispatchquery.NewGetConsignmentNoteByOrderHandler(repo, noteReads...),
			ListConsignmentNotes: dispatchquery.NewListConsignmentNotesPageHandler(
				dispatchadapters.NewConsignmentNoteReader(pool, tx), bridges.NewLeadAssignments(tx), NewProductionHierarchyReader(tx),
				crmadapters.NewLeadDirectory(pool, tx), bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)}, noteReads...),
		},
	}
}
