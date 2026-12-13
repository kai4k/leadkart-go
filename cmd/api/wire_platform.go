// wire_platform.go — the composition root of the Platform module (ADR 0059).

package main

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"

	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// ----- Platform wiring (ADR 0059 — Slice 1) -------------------------------

// wirePlatform wires the Platform module per ADR 0059. Reuses the
// same pgxpool + transactor as Identity (single DB, schema-per-module
// per ADR 0001). Returns an Application + the concrete repository
// pointers — main()'s newServer threads the Application into the HTTP
// handler tree.
func wirePlatform(deps hostDeps) platformapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now

	contacts := platformadapters.NewUnverifiedContactRepository(pool, tx)
	calls := platformadapters.NewVerificationCallRepository(pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx)
	credits := platformadapters.NewLeadCreditRepository(pool, tx)
	tiers := platformadapters.NewLeadTierReader(pool)
	contactReader := platformadapters.NewUnverifiedContactReader(pool, tx)
	outboxEnq := platformadapters.NewOutboxEnqueuer()

	// Platform aggregate-ID factories (Pure Domain refactor — see
	// buildIdentityApp for the canon).
	newContactID := func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }
	newCallID := func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }
	newLeadID := func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }
	newPurchaseID := func() string { return ids.NewV7().String() }

	return platformapp.Application{
		Commands: platformapp.Commands{
			CreateUnverifiedContact: platformcommand.NewCreateUnverifiedContactHandler(contacts, now, newContactID),
			LogVerificationCall:     platformcommand.NewLogVerificationCallHandler(tx, calls, contacts, now, newCallID),
			VerifyUnverifiedContact: platformcommand.NewVerifyUnverifiedContactHandler(tx, contacts, leads, outboxEnq, now, newLeadID),
			RejectUnverifiedContact: platformcommand.NewRejectUnverifiedContactHandler(contacts, now),
			PurchaseLead:            platformcommand.NewPurchaseLeadHandler(tx, leads, credits, tiers, outboxEnq, now, newPurchaseID),
			TopupLeadCredits:        platformcommand.NewTopupLeadCreditsHandler(tx, credits, now),
		},
		Queries: platformapp.Queries{
			ListUnverifiedContacts: platformquery.NewListUnverifiedContactsHandler(contactReader),
			BrowseMarketplace:      platformquery.NewBrowseMarketplaceHandler(leads),
			GetLeadCreditBalance:   platformquery.NewGetLeadCreditBalanceHandler(credits),
		},
	}
}
