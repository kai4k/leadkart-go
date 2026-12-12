package subscribers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	out command.RetryReleasedResult
	err error
}

func (r *recordingRetrier) RetryReleased(_ context.Context, cmd command.RetryReleasedCommand) (command.RetryReleasedResult, error) {
	r.got = append(r.got, cmd)
	return r.out, r.err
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
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches, slog.New(slog.DiscardHandler))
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
	require.Equal(t, bulkimport.ReleasedChunkID(evt.ReleaseID, bulkimport.KindBatches, evt.ImportID), got.ChunkID, "a redelivery is the same chunk")
	require.Equal(t, []bulkimport.RowRef{{RowID: evt.Rows[0].RowID, Version: 4}}, got.Rows, "rows are named, not carried: the retry reads them again")

	require.NoError(t, sub.Handle(ctx, released("products", tid)))
	require.Len(t, products.got, 1)
}

func TestHeldRowsReleased_RefusesAnotherTenantsEnvelope(t *testing.T) {
	t.Parallel()
	products, batches := &recordingRetrier{}, &recordingRetrier{}
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches, slog.New(slog.DiscardHandler))
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), released("products", uuid.New()))
	require.Error(t, err)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, products.got)
}

func TestHeldRowsReleased_AReleaseOutsideItsCascadeIsNonRetryable(t *testing.T) {
	t.Parallel()
	products, batches := &recordingRetrier{}, &recordingRetrier{err: bulkimport.ErrReleaseOutsideCascade}
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches, slog.New(slog.DiscardHandler))
	tid := uuid.New()
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), released("batches", tid))
	require.ErrorIs(t, err, bulkimport.ErrReleaseOutsideCascade)
	require.True(t, messaging.IsNonRetryable(err))
}

func TestHeldRowsReleased_AFailedReadIsRetried(t *testing.T) {
	t.Parallel()
	products, batches := &recordingRetrier{}, &recordingRetrier{err: errors.New("read failed")}
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches, slog.New(slog.DiscardHandler))
	tid := uuid.New()
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), released("batches", tid))
	require.Error(t, err)
	require.False(t, messaging.IsNonRetryable(err), "a transient failure is redelivered")
}

// A row a person closed since the release is left in the inbox and said so, not failed.
func TestHeldRowsReleased_SkippedRowsAreLoggedNotFailed(t *testing.T) {
	t.Parallel()
	skipped := bulkimport.SkippedRow{Ref: bulkimport.RowRef{RowID: uuid.New(), Version: 4}, Reason: bulkimport.ErrHeldRowClosed}
	products, batches := &recordingRetrier{}, &recordingRetrier{out: command.RetryReleasedResult{Skipped: []bulkimport.SkippedRow{skipped}}}
	var buf bytes.Buffer
	sub := subscribers.NewHeldRowsReleasedSubscriber(products, batches, slog.New(slog.NewTextHandler(&buf, nil)))
	tid := uuid.New()
	require.NoError(t, sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), released("batches", tid)))
	require.Contains(t, buf.String(), skipped.Ref.RowID.String())
}
