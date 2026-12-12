package messaging

import (
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/actor"
)

// run passes msg through the middleware to a handler that records the context it saw.
func run(t *testing.T, msg *message.Message) *message.Message {
	t.Helper()
	var seen *message.Message
	_, err := ActorFromMetadata()(func(m *message.Message) ([]*message.Message, error) {
		seen = m
		return nil, nil
	})(msg)
	require.NoError(t, err)
	return seen
}

// A saga step answers as the person who started it, on the operator's behalf when one impersonated
// (design X4E §7): the inbound actor and act_* metadata reach the handler's context, and an outbox
// message written from that context carries them on.
func TestActorFromMetadata_RestoresPersonAndActClaim(t *testing.T) {
	t.Parallel()
	person, operator, session := uuid.NewString(), uuid.NewString(), uuid.NewString()
	msg := message.NewMessage(uuid.NewString(), nil)
	msg.Metadata.Set(HeaderActorID, person)
	msg.Metadata.Set(HeaderActOperatorID, operator)
	msg.Metadata.Set(HeaderActSessionID, session)
	msg.Metadata.Set(HeaderActReason, "ticket 42")

	seen := run(t, msg)

	gotPerson, ok := actor.PersonFromContext(seen.Context())
	require.True(t, ok)
	require.Equal(t, person, gotPerson)
	claim, ok := actclaim.FromContext(seen.Context())
	require.True(t, ok)
	require.Equal(t, actclaim.Claim{OperatorID: operator, SessionID: session, Reason: "ticket 42"}, claim)

	out := message.NewMessage(uuid.NewString(), nil)
	out.SetContext(seen.Context())
	stampOutboxMetadata(out, uuid.New(), nil)
	for _, h := range []string{HeaderActorID, HeaderActOperatorID, HeaderActSessionID, HeaderActReason} {
		require.Equal(t, msg.Metadata.Get(h), out.Metadata.Get(h), h)
	}
}

func TestActorFromMetadata_NoMetadataLeavesCtxBare(t *testing.T) {
	t.Parallel()
	seen := run(t, message.NewMessage(uuid.NewString(), nil))

	_, hasPerson := actor.PersonFromContext(seen.Context())
	_, hasClaim := actclaim.FromContext(seen.Context())
	require.False(t, hasPerson)
	require.False(t, hasClaim)
}

// A claim with a malformed operator id is dropped, never half-restored: the outbox would refuse it anyway.
func TestActorFromMetadata_IgnoresAMalformedActClaim(t *testing.T) {
	t.Parallel()
	msg := message.NewMessage(uuid.NewString(), nil)
	msg.Metadata.Set(HeaderActOperatorID, "not-a-uuid")

	seen := run(t, msg)

	_, hasClaim := actclaim.FromContext(seen.Context())
	require.False(t, hasClaim)
}

// A Pending saga record reads stalled only after every retry of every hop could have run (design X4E §6).
func TestSagaStallAfter_ExceedsTheRetryBudget(t *testing.T) {
	t.Parallel()
	require.Greater(t, SagaStallAfter, RetryBudget(DefaultRetry, defaultHandlerTimeout))
	require.Equal(t, 2*time.Minute, SagaStallAfter)
}
