package messaging

import (
	"testing"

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

// A claim is restored whole or not at all: any act id that is present but malformed drops the claim (the
// outbox and the audit feed refuse a half claim), a reason alone is no claim, and the person is judged apart.
func TestActorFromMetadata_DropsAPartlyMalformedClaimWhole(t *testing.T) {
	t.Parallel()
	valid := uuid.NewString()
	for _, tc := range []struct {
		name     string
		metadata map[string]string
	}{
		{"malformed operator alone", map[string]string{HeaderActOperatorID: "not-a-uuid"}},
		{"malformed operator, valid session", map[string]string{HeaderActOperatorID: "not-a-uuid", HeaderActSessionID: valid, HeaderActReason: "r"}},
		{"valid operator, malformed session", map[string]string{HeaderActOperatorID: valid, HeaderActSessionID: "x", HeaderActReason: "r"}},
		{"reason alone", map[string]string{HeaderActReason: "ticket 42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := message.NewMessage(uuid.NewString(), nil)
			for k, v := range tc.metadata {
				msg.Metadata.Set(k, v)
			}
			_, hasClaim := actclaim.FromContext(run(t, msg).Context())
			require.False(t, hasClaim)
		})
	}
}

// A malformed actor_id restores no person but leaves a valid claim alone, and a valid operator with no session
// is a whole claim (the session is optional).
func TestActorFromMetadata_JudgesThePersonAndTheClaimApart(t *testing.T) {
	t.Parallel()
	operator := uuid.NewString()
	msg := message.NewMessage(uuid.NewString(), nil)
	msg.Metadata.Set(HeaderActorID, "nope")
	msg.Metadata.Set(HeaderActOperatorID, operator)

	ctx := run(t, msg).Context()

	_, hasPerson := actor.PersonFromContext(ctx)
	require.False(t, hasPerson)
	claim, ok := actclaim.FromContext(ctx)
	require.True(t, ok)
	require.Equal(t, actclaim.Claim{OperatorID: operator}, claim)
}

// The request's correlation id crosses the outbox, so a change an event handler makes is history of the same
// request as the change that raised the event.
func TestActorFromMetadata_CarriesTheCorrelationID(t *testing.T) {
	t.Parallel()
	request := uuid.NewString()
	producer := message.NewMessage(uuid.NewString(), nil)
	producer.SetContext(actor.WithCorrelation(producer.Context(), request))
	stampOutboxMetadata(producer, uuid.New(), nil)
	require.Equal(t, request, producer.Metadata.Get(HeaderCorrelationID))

	seen := run(t, producer.Copy())
	require.Equal(t, request, actor.CorrelationFromContext(seen.Context()))
}
