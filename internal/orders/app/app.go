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
	// RequestDiscountApproval asks for a quotation discount above the caller's limit.
	RequestDiscountApproval command.RequestDiscountApprovalHandler
	// PostWriteOff writes off an unpaid balance, or asks for it above the caller's limit.
	PostWriteOff command.PostWriteOffHandler
	// DecideApproval approves, rejects or withdraws a discount or write-off request.
	DecideApproval command.DecideApprovalHandler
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
	// The discount and write-off request reads: a box, one request, the Home window and a
	// quotation's discount summary.
	ListApprovals            query.ListApprovalsHandler
	GetApproval              query.GetApprovalHandler
	OldestDecidableApprovals query.OldestDecidableApprovalsHandler
	QuotationDiscount        query.QuotationDiscountHandler
	// PricingRules is the caller's own pricing rules for the quote editor.
	PricingRules query.PricingRulesHandler
	// OrderReceivable is what an order's invoice owes, from the receivables projection.
	OrderReceivable query.OrderReceivableHandler
	// ListWriteOffsByOrder is an order's write-offs, oldest first.
	ListWriteOffsByOrder query.ListWriteOffsByOrderHandler
}
