// Package app holds the Dispatch module Application facade.
//
// Per TDL Wild Workouts canonical layout: an Application{Commands,
// Queries} struct aggregates concrete handler structs as fields. HTTP
// + event subscribers call `app.Commands.X.Handle(...)` directly —
// no service interface, no mediator.
//
// Composition root (cmd/api/main.go + cmd/worker/main.go) builds an
// Application by wiring concrete adapters into each handler's
// constructor + assembling the facade.
package app

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
)

// OrderLeadResolver answers which lead an order belongs to. The order is Orders' data, so
// the composition root binds this (ADR 0076 N-9): a consignment note follows the
// lead scope of its order.
type OrderLeadResolver interface {
	// LeadOfOrder returns the order's lead id; found is false for an order that
	// does not exist in the tenant.
	LeadOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (leadID string, found bool, err error)
}

// Application is the Dispatch facade. Every external port (HTTP +
// subscribers) takes an Application + dispatches directly into its
// handler fields.
type Application struct {
	Commands Commands
	Queries  Queries

	// The three below let the HTTP port apply the caller's orders scope to a
	// consignment note (ADR 0076 N-9, W3, W11): the reporting tree, the lead
	// assignments and the order-to-lead lookup. All bound in cmd/api.
	LeadTeam        query.TeamReader
	LeadAssignments query.LeadSource
	OrderLeads      OrderLeadResolver

	// Shipments tells the manual create whether the order's goods wait for a note.
	Shipments command.ShipmentReader

	// EwayRule tells the note's read how its company treats a missing e-way bill.
	EwayRule command.EwayRuleReader

	// BusinessDay dates a report's file in the company's civil time.
	BusinessDay query.BusinessDayReader
}

// Commands aggregates all Dispatch command handlers.
type Commands struct {
	CreateConsignmentNote command.CreateConsignmentNoteHandler
	RequestDispatch       command.RequestDispatchHandler
	BulkDispatch          command.BulkDispatchHandler
	MarkInTransit         command.MarkInTransitHandler
	MarkDelivered         command.MarkDeliveredHandler
	MarkFailed            command.MarkFailedHandler
	RecordEwayBill        command.RecordEwayBillHandler
	Redispatch            command.RedispatchHandler
	AmendShipment         command.AmendShipmentHandler
	CorrectStatus         command.CorrectStatusHandler
}

// Queries aggregates all Dispatch query handlers.
type Queries struct {
	GetConsignmentNote        query.GetConsignmentNoteHandler
	GetConsignmentNoteByOrder query.GetConsignmentNoteByOrderHandler
	// ListConsignmentNotes is the keyset list of notes under the orders' lead scope (C-3).
	ListConsignmentNotes query.ListConsignmentNotesPageHandler
	// DispatchRegister is the dispatch register report (PBI-35).
	DispatchRegister query.DispatchRegisterHandler
}
