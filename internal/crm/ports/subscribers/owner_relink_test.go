package subscribers_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

type recordingClaimer struct {
	members []command.ClaimOwnersCommand
	waiting []command.ClaimWaitingCommand
	out     command.ClaimOwnersResult
	err     error
}

func (r *recordingClaimer) Handle(_ context.Context, cmd command.ClaimOwnersCommand) (command.ClaimOwnersResult, error) {
	r.members = append(r.members, cmd)
	return r.out, r.err
}

func (r *recordingClaimer) ClaimWaiting(_ context.Context, cmd command.ClaimWaitingCommand) (command.ClaimOwnersResult, error) {
	r.waiting = append(r.waiting, cmd)
	return r.out, r.err
}

func ownerCtx(t *testing.T, tid uuid.UUID) context.Context {
	t.Helper()
	return tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
}

func TestOwnerRelink_MembersWhoJoinedClaimTheirCustomers(t *testing.T) {
	t.Parallel()
	tid, m1, m2 := uuid.New(), uuid.New(), uuid.New()
	c := &recordingClaimer{out: command.ClaimOwnersResult{Claimed: map[string][]crmlead.ID{m1.String(): {"lead-1"}}}}
	sub := subscribers.NewOwnerRelinkSubscriber(c)
	ctx, audit := messaging.CaptureAudit(ownerCtx(t, tid))

	require.NoError(t, sub.HandleMembersRegistered(ctx, &identityevents.MembersRegisteredV1{TenantIDClaim: tid,
		Items: []identityevents.MemberRegisteredItem{{MembershipID: m1}, {MembershipID: m2}}}))
	require.Equal(t, []command.ClaimOwnersCommand{{TenantID: tenantOf(tid), Members: []string{m1.String(), m2.String()}}}, c.members)

	var row struct {
		Handler string `json:"handler"`
	}
	raw := audit()
	require.NoError(t, json.Unmarshal(raw, &row), string(raw))
	require.Contains(t, string(raw), "lead-1", "the audit row names what was claimed")
}

func TestOwnerRelink_AProfileUpdateClaimsOnlyWhenTheMemberHasAMobile(t *testing.T) {
	t.Parallel()
	tid, m := uuid.New(), uuid.New()
	c := &recordingClaimer{}
	sub := subscribers.NewOwnerRelinkSubscriber(c)

	require.NoError(t, sub.HandleProfileUpdated(ownerCtx(t, tid), &identityevents.MembershipProfileUpdatedV1{TenantIDClaim: tid, MembershipID: m}))
	require.Empty(t, c.members, "a profile without a mobile claims nothing new")

	require.NoError(t, sub.HandleProfileUpdated(ownerCtx(t, tid), &identityevents.MembershipProfileUpdatedV1{TenantIDClaim: tid, MembershipID: m, Mobile: "+919876543210"}))
	require.Equal(t, []string{m.String()}, c.members[0].Members)
}

func TestOwnerRelink_AReturningMemberClaims(t *testing.T) {
	t.Parallel()
	tid, m := uuid.New(), uuid.New()
	c := &recordingClaimer{}
	require.NoError(t, subscribers.NewOwnerRelinkSubscriber(c).HandleReactivated(ownerCtx(t, tid), &identityevents.MembershipReactivatedV1{TenantIDClaim: tid, MembershipID: m}))
	require.Equal(t, []string{m.String()}, c.members[0].Members)
}

func TestOwnerRelink_ALandedChunkClaimsItsWaitingCustomers(t *testing.T) {
	t.Parallel()
	tid, l1 := uuid.New(), uuid.New()
	c := &recordingClaimer{}
	sub := subscribers.NewOwnerRelinkSubscriber(c)
	evt := &integrationevents.CustomersImportedV1{TenantIDClaim: tid, LeadIDs: []uuid.UUID{l1}}
	evt.Kind = bulkimport.KindCustomers

	require.NoError(t, sub.HandleCustomersImported(ownerCtx(t, tid), evt))
	require.Equal(t, []command.ClaimWaitingCommand{{TenantID: tenantOf(tid), LeadIDs: []crmlead.ID{crmlead.ID(l1.String())}}}, c.waiting)

	require.NoError(t, sub.HandleCustomersImported(ownerCtx(t, tid), &integrationevents.CustomersImportedV1{TenantIDClaim: tid}))
	require.Len(t, c.waiting, 1, "a chunk that landed nothing claims nothing")
}

func TestOwnerRelink_RefusesAForeignEnvelopeAndRetriesAFailure(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	c := &recordingClaimer{}
	sub := subscribers.NewOwnerRelinkSubscriber(c)
	evt := &identityevents.MembersRegisteredV1{TenantIDClaim: tid, Items: []identityevents.MemberRegisteredItem{{MembershipID: uuid.New()}}}

	err := sub.HandleMembersRegistered(ownerCtx(t, uuid.New()), evt)
	require.True(t, messaging.IsNonRetryable(err), "%v", err)
	require.Empty(t, c.members)

	c.err = errors.New("db down")
	err = sub.HandleMembersRegistered(ownerCtx(t, tid), evt)
	require.Error(t, err)
	require.False(t, messaging.IsNonRetryable(err))
}

func TestOwnerRelinkHandlers_AreFourAndReplaySafe(t *testing.T) {
	t.Parallel()
	require.Empty(t, subscribers.OwnerRelinkHandlers(nil))
	hs := subscribers.OwnerRelinkHandlers(subscribers.NewOwnerRelinkSubscriber(&recordingClaimer{}))
	require.Len(t, hs, 4)
	names := messaging.ReplaySafeHandlerNames(hs)
	for _, want := range []string{subscribers.HandlerOwnerRelinkMembers, subscribers.HandlerOwnerRelinkProfile,
		subscribers.HandlerOwnerRelinkReactivated, subscribers.HandlerOwnerRelinkCustomers} {
		require.True(t, slices.Contains(names, want), "%s is replay-safe", want)
	}
}

func tenantOf(id uuid.UUID) tenant.ID { return tenant.ID(id.String()) }
