//go:build integration

// arch-test:no-synctest — the proofs run against a real Postgres; there is no clock-only seam to fake.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-parallel — the fixtures truncate the shared database.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// A call keeps its consent answer, a rejection keeps its reason code, and both come back through the reader.
func TestVerifyConsent_CallAnswerAndRejectionCodeRoundTrip(t *testing.T) {
	rig := newSupplyRig(t)
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	id := rig.created(t, "Consent Pharma", uniqueMobile())
	yes := true
	logCall := command.NewLogVerificationCallHandler(rig.tx, adapters.NewVerificationCallRepository(platformPool(t), rig.tx), rig.contacts, nowUTC,
		func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	_, err := logCall.Handle(t.Context(), command.LogVerificationCallCommand{ContactID: id, Outcome: verificationcall.OutcomeNoAnswer, LoggedBy: agent, ConsentGiven: &yes})
	require.NoError(t, err)
	require.NoError(t, command.NewRejectUnverifiedContactHandler(rig.contacts, nowUTC).Handle(t.Context(),
		command.RejectUnverifiedContactCommand{ContactID: id, ReasonCode: unverifiedcontact.ReasonNoConsent, Reason: "declined", RejectedBy: agent}))

	d, err := rig.reader.GetContact(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, string(unverifiedcontact.ReasonNoConsent), d.RejectionReasonCode)
	calls, err := rig.reader.ListContactCalls(t.Context(), id, query.ContactCallSortNewest, emptyCursor, 10)
	require.NoError(t, err)
	require.Len(t, calls, 1)
	require.NotNil(t, calls[0].ConsentGiven)
	require.True(t, *calls[0].ConsentGiven)
}

// Publishing the same verified contact twice (a redelivered event) is a no-op the second time, and the contact reads as published.
func TestPublishLead_ReplayLeavesOneLeadOnTheRealTables(t *testing.T) {
	rig := newSupplyRig(t)
	pool := platformPool(t)
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	id := rig.created(t, "Publish Pharma", uniqueMobile())
	leadID := platformlead.ID(ids.NewV7().String())
	verify := command.NewVerifyUnverifiedContactHandler(rig.tx, rig.contacts, adapters.NewLeadTierReader(pool), adapters.NewOutboxEnqueuer(), nowUTC,
		func() platformlead.ID { return leadID })
	out, err := verify.Handle(t.Context(), command.VerifyUnverifiedContactCommand{ContactID: id, VerifiedBy: agent, Tier: platformlead.TierStandard, ConsentGiven: true})
	require.NoError(t, err)
	require.Equal(t, leadID, out.PlatformLeadID)
	d, err := rig.reader.GetContact(t.Context(), id)
	require.NoError(t, err)
	require.True(t, d.Publishing, "the lead is not written until the worker step runs")

	leads := adapters.NewPlatformLeadRepository(pool, rig.tx)
	publish := command.NewPublishLeadHandler(rig.tx, rig.contacts, adapters.NewMobileRegistry(pool), leads, adapters.NewOutboxEnqueuer(), nowUTC)
	ev := integrationevents.ContactVerifiedV1{ContactID: id.String(), PlatformLeadID: leadID.String(), Tier: "standard", SaleLimit: 3, BasePricePaisa: 50000,
		VerifiedVia: "call", VerifiedByMembershipID: agent.String(), OccurredAtUTC: nowUTC()}
	for range 2 {
		require.NoError(t, publish.Handle(t.Context(), command.PublishLeadCommand{Event: ev}))
	}
	published, err := leads.GetByID(t.Context(), leadID)
	require.NoError(t, err)
	require.Equal(t, leadID, published.ID())
	d, err = rig.reader.GetContact(t.Context(), id)
	require.NoError(t, err)
	require.False(t, d.Publishing)
}
