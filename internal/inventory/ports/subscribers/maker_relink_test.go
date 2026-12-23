package subscribers_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
	"github.com/stretchr/testify/require"
	"log/slog"
	"slices"
	"testing"
)

type recordingLinker struct {
	got     []command.LinkMakersCommand
	waiting []command.LinkWaitingCommand
	out     command.LinkMakersResult
	err     error
}

func (r *recordingLinker) Handle(_ context.Context, cmd command.LinkMakersCommand) (command.LinkMakersResult, error) {
	r.got = append(r.got, cmd)
	return r.out, r.err
}

func (r *recordingLinker) LinkWaiting(_ context.Context, cmd command.LinkWaitingCommand) (command.LinkMakersResult, error) {
	r.waiting = append(r.waiting, cmd)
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

func relinkSub(l *recordingLinker) *subscribers.MakerRelinkSubscriber {
	return subscribers.NewMakerRelinkSubscriber(l, slog.New(slog.DiscardHandler))
}

func envelope(t *testing.T, tid uuid.UUID) context.Context {
	t.Helper()
	return tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
}

func TestMakerRelink_LinksTheKeysAChunkLanded(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	tid := uuid.New()
	evt := suppliersImported(tid, "S1", "S2")

	require.NoError(t, relinkSub(linker).Handle(envelope(t, tid), evt))
	require.Len(t, linker.got, 1)
	require.Equal(t, tid.String(), linker.got[0].TenantID.String())
	require.Equal(t, []string{"S1", "S2"}, linker.got[0].SupplierKeys)
	require.Equal(t, bulkimport.Actor{MembershipID: evt.ActorMembershipID}, linker.got[0].Actor)
}

func TestMakerRelink_AChunkThatLandedNothingIsNothing(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	tid := uuid.New()
	require.NoError(t, relinkSub(linker).Handle(envelope(t, tid), suppliersImported(tid)))
	require.Empty(t, linker.got)
}

func TestMakerRelink_RefusesAnotherTenantsEnvelope(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	sub := relinkSub(linker)
	err := sub.Handle(envelope(t, uuid.New()), suppliersImported(uuid.New(), "S1"))
	require.Error(t, err)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, linker.got)
	err = sub.HandleProductsRegistered(envelope(t, uuid.New()), &inventoryevents.ProductsRegisteredV1{
		Source: "import", TenantIDClaim: uuid.New(), Items: []inventoryevents.ProductRegisteredItem{{ProductID: uuid.New()}}})
	require.True(t, messaging.IsNonRetryable(err))
	err = sub.HandleBatchesRegistered(envelope(t, uuid.New()), &inventoryevents.BatchesRegisteredV1{
		Source: "import", TenantIDClaim: uuid.New(), Items: []inventoryevents.BatchRegisteredItem{{BatchID: uuid.New()}}})
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, linker.waiting)
}

func TestMakerRelink_AFailedReadIsRetried(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{err: errors.New("db down")}
	tid := uuid.New()
	err := relinkSub(linker).Handle(envelope(t, tid), suppliersImported(tid, "S1"))
	require.Error(t, err)
	require.False(t, messaging.IsNonRetryable(err), "the router tries it again")
}

// The audit row of the message says which handler ran and what it changed: the products and batches linked
// per supplier key, and the ones whose supplier name the domain refused. Its payload tells it from the
// imports module's row for the same message.
func TestMakerRelink_AnnotatesTheAuditRowWithWhatItChanged(t *testing.T) {
	t.Parallel()
	pid, bid, refused := product.ID(uuid.NewString()), batch.ID(uuid.NewString()), uuid.NewString()
	linker := &recordingLinker{out: command.LinkMakersResult{
		Linked:  []command.LinkedMaker{{SupplierKey: "S1", ProductIDs: []product.ID{pid}, BatchIDs: []batch.ID{bid}}},
		Refused: []string{refused},
	}}
	tid := uuid.New()
	ctx, annotated := messaging.CaptureAudit(envelope(t, tid))
	require.NoError(t, relinkSub(linker).Handle(ctx, suppliersImported(tid, "S1")))
	got := string(annotated())
	for _, want := range []string{subscribers.HandlerMakerRelink, `"supplier_key":"S1"`, pid.String(), bid.String(), refused} {
		require.Contains(t, got, want)
	}
}

func TestMakerRelink_ANoOpLeavesTheAuditRowPlain(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	ctx, annotated := messaging.CaptureAudit(envelope(t, tid))
	require.NoError(t, relinkSub(&recordingLinker{}).Handle(ctx, suppliersImported(tid, "S1")))
	require.Contains(t, string(annotated()), subscribers.HandlerMakerRelink, "the row still names the handler")
}

func TestMakerRelink_AWarnTellsTheRefusedRecords(t *testing.T) {
	t.Parallel()
	refused := uuid.NewString()
	var buf bytes.Buffer
	linker := &recordingLinker{out: command.LinkMakersResult{Refused: []string{refused}}}
	sub := subscribers.NewMakerRelinkSubscriber(linker, slog.New(slog.NewJSONHandler(&buf, nil)))
	tid := uuid.New()
	require.NoError(t, sub.Handle(envelope(t, tid), suppliersImported(tid, "S1")))
	require.Contains(t, buf.String(), refused)
}

// Inventory's own import chunks, once committed, link the records that name a supplier that landed
// meanwhile (the other half of the race with the supplier's landing event).
func TestMakerRelink_AnImportChunkOfOurOwnLinksItsWaitingRecords(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	sub := relinkSub(linker)
	tid, p1, b1 := uuid.New(), uuid.New(), uuid.New()
	ctx := envelope(t, tid)

	require.NoError(t, sub.HandleProductsRegistered(ctx, &inventoryevents.ProductsRegisteredV1{
		Source: "import", TenantIDClaim: tid, Items: []inventoryevents.ProductRegisteredItem{{ProductID: p1}}}))
	require.NoError(t, sub.HandleBatchesRegistered(ctx, &inventoryevents.BatchesRegisteredV1{
		Source: "import", TenantIDClaim: tid, Items: []inventoryevents.BatchRegisteredItem{{BatchID: b1}}}))
	require.Len(t, linker.waiting, 2)
	require.Equal(t, []product.ID{product.ID(p1.String())}, linker.waiting[0].ProductIDs)
	require.Equal(t, []batch.ID{batch.ID(b1.String())}, linker.waiting[1].BatchIDs)

	linker.waiting = nil
	require.NoError(t, sub.HandleProductsRegistered(ctx, &inventoryevents.ProductsRegisteredV1{
		Source: "manual", TenantIDClaim: tid, Items: []inventoryevents.ProductRegisteredItem{{ProductID: p1}}}))
	require.Empty(t, linker.waiting, "a product made by hand names no supplier key")
}

// The records of an import's own chunk are linked as the member the chunk's event names, so the link's own
// events and rows say who made them; an event of LeadKart staff names none.
func TestMakerRelink_OwnChunkLinksAsTheMemberTheEventNames(t *testing.T) {
	t.Parallel()
	linker := &recordingLinker{}
	tid, by := uuid.New(), uuid.New()
	sub := relinkSub(linker)
	require.NoError(t, sub.HandleProductsRegistered(envelope(t, tid), &inventoryevents.ProductsRegisteredV1{
		Source: "import", TenantIDClaim: tid, CreatedByMembershipID: by, Items: []inventoryevents.ProductRegisteredItem{{ProductID: uuid.New()}}}))
	require.NoError(t, sub.HandleBatchesRegistered(envelope(t, tid), &inventoryevents.BatchesRegisteredV1{
		Source: "import", TenantIDClaim: tid, CreatedByMembershipID: by, Items: []inventoryevents.BatchRegisteredItem{{BatchID: uuid.New()}}}))
	require.NoError(t, sub.HandleProductsRegistered(envelope(t, tid), &inventoryevents.ProductsRegisteredV1{
		Source: "import", TenantIDClaim: tid, Items: []inventoryevents.ProductRegisteredItem{{ProductID: uuid.New()}}}))
	require.Len(t, linker.waiting, 3)
	require.Equal(t, bulkimport.Actor{MembershipID: by}, linker.waiting[0].Actor)
	require.Equal(t, bulkimport.Actor{MembershipID: by}, linker.waiting[1].Actor)
	require.Equal(t, bulkimport.Actor{}, linker.waiting[2].Actor)
}

// The three maker relink handlers are replay-safe (a link clears the wait with the maker), and a nil
// subscriber registers none.
func TestMakerRelinkHandlers_AreThreeAndReplaySafe(t *testing.T) {
	t.Parallel()
	require.Empty(t, subscribers.MakerRelinkHandlers(nil))
	hs := subscribers.MakerRelinkHandlers(relinkSub(&recordingLinker{}))
	require.Len(t, hs, 3)
	names := messaging.ReplaySafeHandlerNames(hs)
	for _, want := range []string{subscribers.HandlerMakerRelink, subscribers.HandlerMakerRelinkProducts, subscribers.HandlerMakerRelinkBatches} {
		require.True(t, slices.Contains(names, want), "%s is replay-safe", want)
	}
}
