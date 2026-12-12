package subscribers_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

type recordingRetrier struct {
	got []command.RetryReleasedCommand
}

func (r *recordingRetrier) RetryReleased(_ context.Context, cmd command.RetryReleasedCommand) (bulkimport.LandingResult, error) {
	r.got = append(r.got, cmd)
	return bulkimport.LandingResult{}, nil
}

func released(kind string, tenantID uuid.UUID) *importsevents.HeldRowsReleasedV1 {
	return &importsevents.HeldRowsReleasedV1{
		ReleaseID: uuid.New(), TenantIDClaim: tenantID, ImportID: uuid.New(), Kind: kind,
		Actor:        bulkimport.Actor{MembershipID: uuid.New()},
		CascadeKinds: []string{"products", "batches"},
		Rows:         []importsevents.ReleasedRow{{RowID: uuid.New(), Version: 4, SourceKey: "B1", Payload: json.RawMessage(`{"source_key":"B1"}`)}},
	}
}

func TestHeldRowsReleased_LandsOnlyInventoryKinds(t *testing.T) {
	t.Parallel()
	products, batches := &recordingRetrier{}, &recordingRetrier{}
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches)
	tid := uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	require.NoError(t, sub.Handle(ctx, released("suppliers", tid)), "another module's kind is not ours")
	require.Empty(t, products.got)
	require.Empty(t, batches.got)

	evt := released("batches", tid)
	require.NoError(t, sub.Handle(ctx, evt))
	require.Empty(t, products.got)
	require.Len(t, batches.got, 1)
	got := batches.got[0]
	require.Equal(t, evt.ImportID, got.ImportID)
	require.Equal(t, evt.Actor, got.Actor)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, got.CascadeKinds)
	require.Equal(t, uuid.NewSHA1(evt.ReleaseID, []byte("batches"+evt.ImportID.String())), got.ChunkID, "a redelivery is the same chunk")
	require.Equal(t, []command.ReleasedRow{{RowID: evt.Rows[0].RowID, Version: 4, Payload: evt.Rows[0].Payload}}, got.Rows)

	require.NoError(t, sub.Handle(ctx, released("products", tid)))
	require.Len(t, products.got, 1)
}

func TestHeldRowsReleased_RefusesAnotherTenantsEnvelope(t *testing.T) {
	t.Parallel()
	products, batches := &recordingRetrier{}, &recordingRetrier{}
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches)
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), released("products", uuid.New()))
	require.Error(t, err)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, products.got)
}
