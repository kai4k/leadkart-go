// Package app holds the Platform module Application facade.
//
// Per TDL Wild Workouts: an Application{Commands, Queries} struct aggregates
// concrete handler structs; ports call app.Commands.X.Handle(...) directly —
// no service interface, no mediator. The composition root (cmd/api/main.go)
// wires adapters into each handler. Tests build a partial Application with
// fakes for the handlers under test.
package app

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// Application is the Platform facade. Ports take an Application and dispatch
// directly into its handler fields.
type Application struct {
	Commands Commands
	Queries  Queries
	// LeadTeam and Members judge who a purchase may be assigned to (the CRM's own rule, ADR 0076 W5); the composition root binds the reporting tree.
	LeadTeam TeamReader
	Members  CurrentMemberChecker
}

// Commands aggregates the Platform command handlers, one field per use case.
type Commands struct {
	CreateUnverifiedContact command.CreateUnverifiedContactHandler
	LogVerificationCall     command.LogVerificationCallHandler
	VerifyUnverifiedContact command.VerifyUnverifiedContactHandler
	RejectUnverifiedContact command.RejectUnverifiedContactHandler
	EditUnverifiedContact   command.EditUnverifiedContactHandler
	SetDoNotContact         command.SetDoNotContactHandler
	RequestPurchase         command.RequestPurchaseHandler
	Checkout                command.CheckoutHandler
	RetryPurchase           command.RetryPurchaseHandler
	ChargeAccount           command.ChargeAccountHandler
	ConfirmPurchase         command.ConfirmPurchaseHandler
	FailPurchase            command.FailPurchaseHandler
	SetEntitlement          command.SetEntitlementHandler
	ImportContacts          command.ImportContactsHandler
	ApproveUpload           command.ApproveUploadHandler
	EditListing             command.EditListingHandler
	UnlistLead              command.UnlistLeadHandler
	RelistLead              command.RelistLeadHandler
	ReverifyContact         command.ReverifyContactHandler
	SetTier                 command.SetTierHandler
	SetDiscountRule         command.SetDiscountRuleHandler
}

// Queries aggregates the Platform read-side query handlers.
type Queries struct {
	ListUnverifiedContacts query.ListUnverifiedContactsHandler
	GetContactDetail       query.GetContactDetailHandler
	ListContactCalls       query.ListContactCallsHandler
	BrowseMarketplace      query.BrowseMarketplaceHandler
	GetMarketplaceLead     query.GetMarketplaceLeadHandler
	LeadVisible            query.LeadVisibleHandler
	GetLeadAccount         query.GetLeadAccountHandler
	ListEntitlements       query.ListEntitlementsHandler
	GetEntitlement         query.GetEntitlementHandler
	GetPurchase            query.GetPurchaseHandler
	ListPurchases          query.ListPurchasesHandler
	ListWalletEntries      query.ListWalletEntriesHandler
	ListUploads            query.ListUploadsHandler
	GetUpload              query.GetUploadHandler
	ListCatalogue          query.ListCatalogueHandler
	GetCatalogueLead       query.GetCatalogueLeadHandler
	GetTiers               query.GetTiersHandler
	GetDiscountRule        query.GetDiscountRuleHandler
}

// TeamReader answers who reports to a member: the team tier of the lead scope a purchase's assignee is judged in.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// CurrentMemberChecker answers whether a member is still with the company (Active or Inactive, not Left, ADR 0079).
type CurrentMemberChecker interface {
	IsCurrentMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error)
}
