package bulkimport_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

func TestChunkFacts_WireShapeLeavesTheUnusedActorOut(t *testing.T) {
	t.Parallel()
	f := bulkimport.ChunkFacts{
		ImportID:          uuid.MustParse("3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64"),
		ChunkID:           uuid.MustParse("0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"),
		Kind:              bulkimport.KindUsers,
		FileName:          "team.xlsx",
		ActorMembershipID: uuid.MustParse("9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a"),
		Created:           3,
		LastChunk:         true,
		At:                time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
	}
	b, err := json.Marshal(f)
	require.NoError(t, err)
	require.JSONEq(t, `{"import_id":"3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64","chunk_id":"0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f","kind":"users","file_name":"team.xlsx","actor_membership_id":"9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a","created":3,"failed":0,"last_chunk":true,"occurred_at_utc":"2026-12-07T10:00:00Z"}`, string(b))
}

// A refused commit retried under the same X-Command-Id (the idempotency middleware replays only 2xx
// answers, so the retry runs again and is refused again) names the same refusal chunk, so the import
// log counts it once; another command, import or company is another chunk.
func TestRefusalChunkID_OnePerCommand(t *testing.T) {
	t.Parallel()
	tenant, imp, cmd := uuid.New(), uuid.New(), uuid.New()
	id := bulkimport.RefusalChunkID(tenant, imp, cmd)
	require.Equal(t, id, bulkimport.RefusalChunkID(tenant, imp, cmd))
	require.NotEqual(t, uuid.Nil, id)
	require.NotEqual(t, id, bulkimport.RefusalChunkID(tenant, imp, uuid.New()))
	require.NotEqual(t, id, bulkimport.RefusalChunkID(tenant, uuid.New(), cmd))
	require.NotEqual(t, id, bulkimport.RefusalChunkID(uuid.New(), imp, cmd))
	require.NotEqual(t, cmd, id, "the chunk id is not the command id itself")
	require.Equal(t, uuid.Version(5), id.Version())
}

// A per-row kind's chunk also says how many of its created rows are incomplete and how many rows
// were already there; an inbox retry is marked so the import log moves rows out of failed.
func TestChunkFacts_PerRowCounts(t *testing.T) {
	t.Parallel()
	f := bulkimport.ChunkFacts{
		ImportID: uuid.MustParse("3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64"), ChunkID: uuid.MustParse("0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"),
		Kind: bulkimport.KindProducts, FileName: "import.xlsx", OperatorPersonID: uuid.MustParse("9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a"),
		Created: 8, Incomplete: 3, AlreadyThere: 2, Failed: 1, Retry: true, At: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
	}
	b, err := json.Marshal(f)
	require.NoError(t, err)
	require.JSONEq(t, `{"import_id":"3f9a2f1e-6d3c-4b7a-9a51-2c1f0e8d7b64","chunk_id":"0b6f2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f","kind":"products","file_name":"import.xlsx","operator_person_id":"9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a","created":8,"incomplete":3,"already_there":2,"failed":1,"retry":true,"last_chunk":false,"occurred_at_utc":"2026-12-09T10:00:00Z"}`, string(b))
}
