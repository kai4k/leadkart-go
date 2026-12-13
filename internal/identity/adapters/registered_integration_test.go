//go:build integration

// arch-test:no-timeout-needed — a handful of statements per test on t.Context().
//
// SQL-CONTRACT COVERAGE (design 2026-12-12 §4.8): both creation paths of a membership publish the
// same fact. Add drains one Registered, AddMany a chunk's N, each as ONE
// identity.members_registered.v1 event in the writing transaction; the old per-member
// membership_created.v1 is gone.

package adapters_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// registeredEvents are the members_registered messages of the outbox, decoded; the old
// per-member membership_created.v1 fails the test.
func registeredEvents(t *testing.T, fix *outboxFixture) []integrationevents.MembersRegisteredV1 {
	t.Helper()
	var out []integrationevents.MembersRegisteredV1
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, fix.pool) {
		switch typ := row.Message.Metadata.Get(messaging.HeaderEventType); typ {
		case "identity.membership_created.v1":
			t.Fatal("identity.membership_created.v1 must be gone")
		case "identity.members_registered.v1":
			var e integrationevents.MembersRegisteredV1
			require.NoError(t, json.Unmarshal(row.Message.Payload, &e))
			out = append(out, e)
		}
	}
	return out
}

// arch-test:no-parallel — subscriber-fixture test; uses TruncateAll
// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
func TestMembershipRepository_Add_DrainsOneRegisteredEvent(t *testing.T) {
	sharedPG.TruncateAll(t)
	fix := newOutboxFixture(t)
	r := newImportRig(t, fix.pool)
	tid := r.tn
	p := awaiting(t, 1)[0]
	require.NoError(t, r.persons.Add(t.Context(), p))
	m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tid, membership.ID(""), testNow)
	require.NoError(t, err)
	require.NoError(t, r.members.Add(ctxOf(t, tid), m))

	got := registeredEvents(t, fix)
	require.Len(t, got, 1)
	require.Equal(t, "manual", got[0].Source)
	require.Len(t, got[0].Items, 1)
	require.Equal(t, m.ID().String(), got[0].Items[0].MembershipID.String())
}

// arch-test:no-parallel — subscriber-fixture test; uses TruncateAll
// (strict-TDL outbox-observation rule per ADR 0062 Amendment 1).
func TestMembershipRepository_AddMany_DrainsOneBatchedRegisteredEvent(t *testing.T) {
	sharedPG.TruncateAll(t)
	fix := newOutboxFixture(t)
	r := newImportRig(t, fix.pool)
	imp := ids.NewV7().String()
	ps := awaiting(t, 3)
	ms := imported(t, r.tn, imp, ps, []role.ID{r.role}, func(i int) int {
		if i == 2 {
			return 0
		}
		return -1
	})
	require.NoError(t, r.writeChunk(t, ps, ms, historyOf(r.tn, ms, imp)))

	got := registeredEvents(t, fix)
	require.Len(t, got, 1)
	require.Equal(t, "import", got[0].Source)
	require.Equal(t, imp, got[0].ImportID.String())
	require.Len(t, got[0].Items, 3)
	require.Equal(t, ms[0].ID().String(), got[0].Items[2].ReportsTo.String())
}
