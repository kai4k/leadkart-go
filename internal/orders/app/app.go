// Package app holds the Orders module Application facade.
//
// TDL Wild Workouts layout: an Application{Commands, Queries} struct aggregates
// concrete handler structs as fields. HTTP + event subscribers call
// `app.Commands.X.Handle(...)` / `app.Queries.Y.Handle(...)` directly — no
// service interface, no mediator. The composition root (cmd/api + cmd/worker)
// builds the Application by wiring concrete adapters into each constructor.
package app

import (
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Application is the Orders facade.
type Application struct {
	Commands Commands
	Queries  Queries
	// LeadTeam answers who reports to a member. The HTTP port needs it to resolve a
	// caller's team scope (leadscope, ADR 0075) before it calls the scoped queries.
	LeadTeam leadscope.TeamReader
	// Leads answers which member a lead is assigned to. The HTTP port needs it to check
	// that a new quotation's lead is in the caller's scope (ADR 0076 W3).
	Leads leadscope.LeadSource
}

// Commands aggregates all Orders command handlers (BRD §6.4 + ADR 0063 saga).
type Commands struct {
	CreateQuotation    command.CreateQuotationHandler
	ReviseQuotation    command.ReviseQuotationHandler
	ApproveQuotation   command.ApproveQuotationHandler
	RejectQuotation    command.RejectQuotationHandler
	RecordTokenPayment command.RecordTokenPaymentHandler
	ConfirmOrder       command.ConfirmOrderHandler
	PackOrder          command.PackOrderHandler
	InvoiceOrder       command.InvoiceOrderHandler
	AttachConsignment  command.AttachConsignmentHandler
	MarkOrderDelivered command.MarkOrderDeliveredHandler
	CompleteOrder      command.CompleteOrderHandler
	CancelOrder        command.CancelOrderHandler
	RecordPayment      command.RecordPaymentHandler
	MintCreditNote     command.MintCreditNoteHandler
	// SetTargets saves a month's sales-target plans (the grid).
	SetTargets command.SetTargetsHandler
}

// Queries aggregates all Orders query handlers.
type Queries struct {
	GetOrder            query.GetOrderHandler
	ListOrdersPage      query.ListOrdersPageHandler
	ListQuotationsPage  query.ListQuotationsPageHandler
	GetQuotation        query.GetQuotationHandler
	GetInvoiceByOrder   query.GetInvoiceByOrderHandler
	ListPaymentsByOrder query.ListPaymentsByOrderHandler
	// ListCreditNotesByOrder is the credit notes of an order's invoice, oldest first (LB-9).
	ListCreditNotesByOrder query.ListCreditNotesByOrderHandler
	// GetPolicy reads the replica of the company commerce policy (ADR 0070).
	GetPolicy query.GetPolicyHandler
	// GetTargets is the sales-target board of a range of months: the caller's scope as a tree.
	GetTargets query.GetTargetsHandler
	// GetTargetHistory is the trail of one member-month's plan.
	GetTargetHistory query.GetTargetHistoryHandler
}
