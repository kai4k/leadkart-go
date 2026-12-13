package subscribers_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

type recordingLinker struct {
	got []command.LinkMakersCommand
	out command.LinkMakersResult
	err error
}

func (r *recordingLinker) Handle(_ context.Context, cmd command.LinkMakersCommand) (command.LinkMakersResult, error) {
	r.got = append(r.got, cmd)
	return r.out, r.err
}

func suppliersImported(tenantID uuid.UUID, keys ...string) *purchaseevents.SuppliersImportedV1 {
	evt := &purchaseevents.SuppliersImportedV1{TenantIDClaim: tenantID}
	evt.ImportID, evt.Kind = uuid.New(), bulkimport.KindSuppliers
	evt.ActorMembershipID = uuid.New()
	for _, k := range keys {
		evt.Claims = append(evt.Claims, bulkimport.Claim{SourceKey: k, RecordID: uuid.NewString()})
	}
	return evt
}

func TestMakerRelink_LinksTheKeysAChunkLanded(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	sub := subscribers.NewMakerRelinkSubscriber(linker, slog.New(slog.DiscardHandler))
	tid := uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	evt := suppliersImported(tid, "S1", "S2")

	require.NoError(t, sub.Handle(ctx, evt))
	require.Len(t, linker.got, 1)
	require.Equal(t, tid.String(), linker.got[0].TenantID.String())
	require.Equal(t, []string{"S1", "S2"}, linker.got[0].SupplierKeys)
	require.Equal(t, bulkimport.Actor{MembershipID: evt.ActorMembershipID}, linker.got[0].Actor)
}

func TestMakerRelink_AChunkThatLandedNothingIsNothing(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	sub := subscribers.NewMakerRelinkSubscriber(linker, slog.New(slog.DiscardHandler))
	tid := uuid.New()
	require.NoError(t, sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), suppliersImported(tid)))
	require.Empty(t, linker.got)
}

func TestMakerRelink_RefusesAnotherTenantsEnvelope(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	sub := subscribers.NewMakerRelinkSubscriber(linker, slog.New(slog.DiscardHandler))
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), suppliersImported(uuid.New(), "S1"))
	require.Error(t, err)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, linker.got)
}

func TestMakerRelink_AFailedReadIsRetried(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{err: errors.New("db down")}
	sub := subscribers.NewMakerRelinkSubscriber(linker, slog.New(slog.DiscardHandler))
	tid := uuid.New()
	err := sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), suppliersImported(tid, "S1"))
	require.Error(t, err)
	require.False(t, messaging.IsNonRetryable(err), "the router tries it again")
}

// A supplier name the domain would not take as a maker is told in the log (a retry would never mend it), with
// the products, and the chunk is not retried for ever.
func TestMakerRelink_TellsTheProductsWhoseMakerWasRejected(t *testing.T) {
	t.Parallel()
	refused := product.ID(uuid.NewString())
	linker := &recordingLinker{out: command.LinkMakersResult{Refused: []product.ID{refused}}}
	var buf bytes.Buffer
	sub := subscribers.NewMakerRelinkSubscriber(linker, slog.New(slog.NewJSONHandler(&buf, nil)))
	tid := uuid.New()
	require.NoError(t, sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), suppliersImported(tid, "S1")))
	require.Contains(t, buf.String(), refused.String())
	require.Contains(t, buf.String(), tid.String())
}
