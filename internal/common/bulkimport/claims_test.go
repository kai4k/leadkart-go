package bulkimport_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

var (
	factsImport = uuid.MustParse("3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64")
	factsChunk  = uuid.MustParse("0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f")
	factsAuthor = bulkimport.Actor{MembershipID: uuid.MustParse("9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a")}
	factsAt     = time.Date(2026, 12, 12, 10, 0, 0, 0, time.FixedZone("IST", 330*60))
)

// A commit's chunk event states every landed row's claim (its key on its record, incomplete or not),
// its holds as the kind built them, and the tally; Failed is the holds the chunk sends to the inbox.
func TestChunkFactsOf_TalliesClaimsHoldsAndRetries(t *testing.T) {
	t.Parallel()
	rows := []bulkimport.Landed{
		{Index: 0, SourceKey: "S1", State: bulkimport.StateCreated, ID: "r1"},
		{Index: 1, SourceKey: "S2", State: bulkimport.StateIncomplete, ID: "r2"},
		{Index: 2, SourceKey: "S3", State: bulkimport.StateAlreadyThere, ID: "r0"},
		{Index: 3, SourceKey: "S4", State: bulkimport.StateToFix},
	}
	holds := []bulkimport.Held{{SourceKey: "S4", Payload: json.RawMessage(`{"source_key":"S4"}`),
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeRequired, Field: "name"}}}}
	c := bulkimport.Chunk{Tenant: "t1", Actor: factsAuthor, ImportID: factsImport, Kind: bulkimport.KindSuppliers,
		FileName: "book.xlsx", LastChunk: true}

	f := bulkimport.ChunkFactsOf(c, rows, holds, nil, factsChunk, factsAt)
	require.Equal(t, bulkimport.ChunkFacts{
		ImportID: factsImport, ChunkID: factsChunk, Kind: bulkimport.KindSuppliers, FileName: "book.xlsx",
		ActorMembershipID: factsAuthor.MembershipID,
		Created:           2, Incomplete: 1, AlreadyThere: 1, Failed: 1, LastChunk: true, At: factsAt.UTC(),
		Claims: []bulkimport.Claim{{SourceKey: "S1", RecordID: "r1"}, {SourceKey: "S2", RecordID: "r2", Incomplete: true}},
		Holds:  holds,
	}, f)

	// A retry from the inbox holds nothing new (its rows are in the inbox already): it states the
	// retried rows' outcomes at the version it read, and the kinds the cascade may release.
	retried := []bulkimport.RetriedRow{
		{RowID: uuid.MustParse("0190c000-0000-7000-8000-000000000010"), Version: 3, State: bulkimport.StateCreated},
		{RowID: uuid.MustParse("0190c000-0000-7000-8000-000000000011"), Version: 1, State: bulkimport.StateToFix,
			Reasons:    []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "M1"}}},
			WaitingFor: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "M1"}},
	}
	c.Retry, c.CascadeKinds = true, []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}
	f = bulkimport.ChunkFactsOf(c, rows[:1], holds, retried, factsChunk, factsAt)
	require.True(t, f.Retry)
	require.Equal(t, 1, f.Created)
	require.Zero(t, f.Failed)
	require.Empty(t, f.Holds)
	require.Equal(t, retried, f.Retried)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, f.CascadeKinds)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "S1", RecordID: "r1"}}, f.Claims)

	// A dry run's or an empty chunk's facts carry no claims, holds or retries on the wire.
	b, err := json.Marshal(bulkimport.ChunkFactsOf(bulkimport.Chunk{ImportID: factsImport, Kind: bulkimport.KindProducts}, nil, nil, nil, factsChunk, factsAt))
	require.NoError(t, err)
	require.JSONEq(t, `{"import_id":"3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64","chunk_id":"0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f","kind":"products","file_name":"","created":0,"failed":0,"last_chunk":false,"occurred_at_utc":"2026-12-12T04:30:00Z"}`, string(b))
}

// The widened facts are a published wire shape: the inbox projection reads it from the outbox.
func TestChunkFacts_ClaimsHoldsAndRetriesWireShape(t *testing.T) {
	t.Parallel()
	f := bulkimport.ChunkFacts{
		ImportID: factsImport, ChunkID: factsChunk, Kind: bulkimport.KindProducts, At: factsAt,
		Claims: []bulkimport.Claim{{SourceKey: "P1", RecordID: "r1", Incomplete: true}},
		Holds: []bulkimport.Held{{SourceKey: "P2", Payload: json.RawMessage(`{"source_key":"P2"}`),
			Reasons:    []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "M1"}}},
			WaitingFor: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "M1"}}},
		Retried:      []bulkimport.RetriedRow{{RowID: uuid.MustParse("0190c000-0000-7000-8000-000000000010"), Version: 2, State: bulkimport.StateIncomplete}},
		CascadeKinds: []bulkimport.Kind{bulkimport.KindBatches},
		Retry:        true,
	}
	b, err := json.Marshal(f)
	require.NoError(t, err)
	require.JSONEq(t, `{"import_id":"3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64","chunk_id":"0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f",
		"kind":"products","file_name":"","created":0,"failed":0,"retry":true,"last_chunk":false,"occurred_at_utc":"2026-12-12T10:00:00+05:30",
		"claims":[{"source_key":"P1","record_id":"r1","incomplete":true}],
		"holds":[{"source_key":"P2","payload":{"source_key":"P2"},"reasons":[{"code":"waiting_for","ref":{"kind":"suppliers","source_key":"M1"}}],"waiting_for":{"kind":"suppliers","source_key":"M1"}}],
		"retried":[{"row_id":"0190c000-0000-7000-8000-000000000010","version":2,"state":"incomplete"}],
		"cascade_kinds":["batches"]}`, string(b))
	var back bulkimport.ChunkFacts
	require.NoError(t, json.Unmarshal(b, &back))
	require.Equal(t, f.Claims, back.Claims)
	require.Equal(t, f.Retried, back.Retried)
	require.Equal(t, f.CascadeKinds, back.CascadeKinds)
}
