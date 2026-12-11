package bulkimport_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// recordingLedger records the one Land of a commit and answers held new rows (or err).
type recordingLedger struct {
	held  int
	err   error
	lands []bulkimport.Landing
}

func (l *recordingLedger) Known(context.Context, tenancy.ID, bulkimport.Kind, []string) (map[string]bulkimport.Known, error) {
	return map[string]bulkimport.Known{}, nil
}

func (l *recordingLedger) Land(_ context.Context, _ tenancy.ID, _ uuid.UUID, _ bulkimport.Kind, _ bulkimport.Actor, in bulkimport.Landing) (int, error) {
	if l.err != nil {
		return 0, l.err
	}
	l.lands = append(l.lands, in)
	return l.held, nil
}

func TestCommit_LandsOnceAndAnswersTheChunkFacts(t *testing.T) {
	t.Parallel()
	actor := bulkimport.Actor{MembershipID: uuid.New()}
	importID, chunkID := uuid.New(), uuid.New()
	at := time.Date(2026, 12, 11, 15, 30, 0, 0, time.FixedZone("IST", 330*60))
	rows := []bulkimport.Landed{
		{Index: 0, SourceKey: "A", State: bulkimport.StateCreated, ID: "a"},
		{Index: 1, SourceKey: "B", State: bulkimport.StateIncomplete, ID: "b"},
		{Index: 2, SourceKey: "C", State: bulkimport.StateAlreadyThere, ID: "c"},
		{Index: 3, SourceKey: "D", State: bulkimport.StateToFix},
	}
	holds := []bulkimport.Held{{SourceKey: "D"}}
	c := bulkimport.Chunk{Tenant: "t", Actor: actor, ImportID: importID, Kind: bulkimport.KindSuppliers, FileName: "s.xlsx", LastChunk: true}

	l := &recordingLedger{held: 1}
	f, err := bulkimport.Commit(t.Context(), l, c, rows, holds, chunkID, at)
	require.NoError(t, err)
	require.Len(t, l.lands, 1)
	require.Equal(t, map[string]string{"A": "a", "B": "b"}, l.lands[0].Claims)
	require.Len(t, l.lands[0].Holds, 1)
	require.Equal(t, bulkimport.ChunkFacts{ImportID: importID, ChunkID: chunkID, Kind: bulkimport.KindSuppliers, FileName: "s.xlsx",
		ActorMembershipID: actor.MembershipID, Created: 2, Incomplete: 1, AlreadyThere: 1, Failed: 1, LastChunk: true, At: at.UTC()}, f)

	// A retry holds nothing (its row is the inbox's already) and fails nothing.
	l = &recordingLedger{held: 3}
	c.Retry = true
	f, err = bulkimport.Commit(t.Context(), l, c, rows, holds, chunkID, at)
	require.NoError(t, err)
	require.Empty(t, l.lands[0].Holds)
	require.Zero(t, f.Failed)
	require.True(t, f.Retry)
}

func TestCommit_AConflictIsTheLedgers(t *testing.T) {
	t.Parallel()
	l := &recordingLedger{err: bulkimport.ErrConflict}
	_, err := bulkimport.Commit(t.Context(), l, bulkimport.Chunk{}, nil, nil, uuid.New(), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	require.ErrorIs(t, err, bulkimport.ErrConflict)
}

func TestForDryRun_DropsTheMintedIDs(t *testing.T) {
	t.Parallel()
	rows := []bulkimport.Landed{
		{State: bulkimport.StateCreated, ID: "minted"}, {State: bulkimport.StateIncomplete, ID: "minted"},
		{State: bulkimport.StateAlreadyThere, ID: "kept"}, {State: bulkimport.StateToFix},
	}
	bulkimport.ForDryRun(rows)
	require.Equal(t, []string{"", "", "kept", ""}, []string{rows[0].ID, rows[1].ID, rows[2].ID, rows[3].ID})
}
