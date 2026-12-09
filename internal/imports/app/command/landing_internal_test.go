package command

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// The pure domain keeps its own copies of the contract's bounds and words; they must stay equal.
func TestLandingWords_PinnedToTheContract(t *testing.T) {
	t.Parallel()
	require.Equal(t, bulkimport.MaxSourceKeyRunes, sourcekey.MaxRunes)
	require.Equal(t, bulkimport.CodeParentDismissed, inbox.CodeParentDismissed)
	require.Equal(t, string(bulkimport.StateCreated), string(inbox.LandedCreated))
	require.Equal(t, string(bulkimport.StateIncomplete), string(inbox.LandedIncomplete))
	require.Equal(t, string(bulkimport.StateAlreadyThere), string(inbox.LandedAlreadyThere))
}

// The fingerprint is of the payload's canonical JSON: member order and spacing do not make a new row;
// a value does. Numbers keep their text.
func TestCanonicalPayload(t *testing.T) {
	t.Parallel()
	a, fpA, err := canonicalPayload(json.RawMessage(`{"source_key":"B1","batch_number":"NX01","mrp":"12.50","qty":4.0}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"batch_number":"NX01","mrp":"12.50","qty":4.0,"source_key":"B1"}`, string(a))
	require.Equal(t, `{"batch_number":"NX01","mrp":"12.50","qty":4.0,"source_key":"B1"}`, string(a))
	require.Len(t, fpA, inbox.FingerprintBytes)

	_, fpB, err := canonicalPayload(json.RawMessage(` { "qty":4.0, "mrp" : "12.50", "batch_number":"NX01", "source_key":"B1" } `))
	require.NoError(t, err)
	require.Equal(t, fpA, fpB)

	_, fpC, err := canonicalPayload(json.RawMessage(`{"source_key":"B1","batch_number":"NX02","mrp":"12.50","qty":4.0}`))
	require.NoError(t, err)
	require.NotEqual(t, fpA, fpC)

	for _, bad := range []string{`{`, `[1]`, `null`, `"x"`, `{} {}`, ``} {
		_, _, err := canonicalPayload(json.RawMessage(bad))
		require.ErrorIs(t, err, inbox.ErrInvalid, bad)
	}
}

func TestInboxReasons_CopyTheContractShape(t *testing.T) {
	t.Parallel()
	got := inboxReasons([]bulkimport.Reason{
		{Code: bulkimport.CodeWaitingFor, Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}},
		{Code: bulkimport.CodeClashesWith, Field: "batch_number", RecordID: "r7"},
	})
	require.Equal(t, []inbox.Reason{
		{Code: "waiting_for", Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}},
		{Code: "clashes_with", Field: "batch_number", RecordID: "r7"},
	}, got)
	require.Nil(t, inboxRef(nil))
	require.Nil(t, inboxReasons(nil))
}

func TestLogActor(t *testing.T) {
	t.Parallel()
	m := uuid.MustParse("0190a000-0000-7000-8000-0000000000aa")
	require.Equal(t, importlog.Actor{MembershipID: membership.ID(m.String())}, logActor(m, uuid.Nil))
	require.Equal(t, importlog.Actor{OperatorPersonID: importlog.PersonID(m.String())}, logActor(uuid.Nil, m))
}

// The hold never hands Postgres a U+0000 (no jsonb or text value holds one), whichever kind built the
// payload: it is removed from the stored payload, and a key holding one is held as no key.
func TestHold_NeverStoresNUL(t *testing.T) {
	t.Parallel()
	canon, _, err := canonicalPayload(json.RawMessage(`{"source_key":"S\u00001","name":"Nul\u0000Co","n":[ "a\u0000" ]}`))
	require.NoError(t, err)
	require.Equal(t, `{"n":["a"],"name":"NulCo","source_key":"S1"}`, string(canon))
	require.Empty(t, heldKey("S\x001"))
	require.Equal(t, "S1", heldKey("S1"))
}
