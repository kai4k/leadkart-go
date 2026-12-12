package integrationevents_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// The release is one tenant's event on its own wire alias; its payload is the rows the owning module
// retries, each at the version the inbox read.
func TestHeldRowsReleasedV1_TopicAndTenant(t *testing.T) {
	t.Parallel()
	tenant := uuid.MustParse("0190c000-0000-7000-8000-0000000000aa")
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	e := integrationevents.HeldRowsReleasedV1{
		ReleaseID:     uuid.MustParse("0190c000-0000-7000-8000-000000000001"),
		TenantIDClaim: tenant,
		ImportID:      uuid.MustParse("0190c000-0000-7000-8000-000000000002"),
		Kind:          string(bulkimport.KindProducts),
		Actor:         bulkimport.Actor{MembershipID: uuid.MustParse("0190c000-0000-7000-8000-0000000000bb")},
		CascadeKinds:  []string{string(bulkimport.KindProducts), string(bulkimport.KindBatches)},
		Rows: []integrationevents.ReleasedRow{{RowID: uuid.MustParse("0190c000-0000-7000-8000-000000000010"), Version: 2,
			SourceKey: "P1", Payload: json.RawMessage(`{"source_key":"P1","name":"Paracip"}`)}},
		OccurredAtUTC: at,
	}
	require.Equal(t, "imports.held_rows_released.v1", e.Topic())
	require.Equal(t, tenant, e.TenantID())
	require.Equal(t, at, e.OccurredAt())
	var _ integrationevents.TenantScoped = e

	b, err := json.Marshal(e)
	require.NoError(t, err)
	require.JSONEq(t, `{"release_id":"0190c000-0000-7000-8000-000000000001","tenant_id":"0190c000-0000-7000-8000-0000000000aa",
		"import_id":"0190c000-0000-7000-8000-000000000002","kind":"products",
		"actor":{"membership_id":"0190c000-0000-7000-8000-0000000000bb"},"cascade_kinds":["products","batches"],
		"rows":[{"row_id":"0190c000-0000-7000-8000-000000000010","version":2,"source_key":"P1","payload":{"source_key":"P1","name":"Paracip"}}],
		"occurred_at_utc":"2026-12-12T10:00:00Z"}`, string(b))
}

// A held row as the inbox reads it is a released row as the event carries it.
func TestReleasedRowOf_CarriesTheRowAtItsVersion(t *testing.T) {
	t.Parallel()
	v := bulkimport.HeldRowView{
		RowID: uuid.MustParse("0190c000-0000-7000-8000-000000000010"), ImportID: uuid.MustParse("0190c000-0000-7000-8000-000000000002"),
		Kind: bulkimport.KindBatches, SourceKey: "B1", Payload: json.RawMessage(`{"source_key":"B1"}`), Version: 4, Open: true,
	}
	require.Equal(t, integrationevents.ReleasedRow{RowID: v.RowID, Version: 4, SourceKey: "B1", Payload: v.Payload},
		integrationevents.ReleasedRowOf(v))
}
