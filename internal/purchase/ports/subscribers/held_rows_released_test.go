package subscribers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

type heldRows map[uuid.UUID]bulkimport.HeldRowView

func (h heldRows) HeldRow(_ context.Context, _ tenancy.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	if v, ok := h[id]; ok {
		return v, nil
	}
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

type chunkLog struct{ events []integrationevents.Event }

func (c *chunkLog) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	c.events = append(c.events, evs...)
	return nil
}

type releaseRig struct {
	sub       *subscribers.HeldRowsReleasedSubscriber
	held      heldRows
	suppliers *suppliertest.FakeRepository
	payables  *openingpayabletest.FakeRepository
	chunks    *chunkLog
	tid       uuid.UUID
	logs      *bytes.Buffer
}

func newReleaseRig() *releaseRig {
	r := &releaseRig{held: heldRows{}, suppliers: suppliertest.NewFakeRepository(), payables: openingpayabletest.NewFakeRepository(),
		chunks: &chunkLog{}, tid: uuid.New(), logs: &bytes.Buffer{}}
	now := func() time.Time { return at }
	sup := command.NewImportSuppliersHandler(tenantUoW{}, r.suppliers, r.held, r.chunks, now,
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, uuid.New)
	pay := command.NewImportOpeningPayablesHandler(tenantUoW{}, noMoneyLock{}, r.payables, billtest.NewFakeRepository(), r.suppliers, r.held, r.chunks, now,
		func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }, uuid.New)
	r.sub = subscribers.NewHeldRowsReleasedSubscriber(sup, pay, slog.New(slog.NewJSONHandler(r.logs, nil)))
	return r
}

// release holds row (of kind, open at version 2) and answers the event that releases it.
func (r *releaseRig) release(kind bulkimport.Kind, imp uuid.UUID, row any) *importsevents.HeldRowsReleasedV1 {
	payload, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	id := uuid.New()
	r.held[id] = bulkimport.HeldRowView{RowID: id, ImportID: imp, Kind: kind, Payload: payload, Version: 2, Open: true}
	return &importsevents.HeldRowsReleasedV1{ReleaseID: uuid.New(), TenantIDClaim: r.tid, ImportID: imp, Kind: string(kind),
		Actor:        bulkimport.Actor{MembershipID: uuid.New()},
		CascadeKinds: []string{string(kind), string(bulkimport.KindOpeningPayables), "nonsense"},
		Rows:         []importsevents.ReleasedRow{{RowID: id, Version: 2, Payload: payload}}, OccurredAtUTC: at}
}

func (r *releaseRig) handle(t *testing.T, ev *importsevents.HeldRowsReleasedV1) error {
	t.Helper()
	return r.sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(r.tid.String())), ev)
}

// The kinds Purchase owns land here, under the import that held them; a release of another module's kind
// is none of its business.
func TestHeldRowsReleased_LandsOnlyPurchaseKinds(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	imp := uuid.New()

	require.NoError(t, r.handle(t, r.release(bulkimport.KindProducts, imp, map[string]string{"source_key": "P1", "name": "Tablet"})))
	require.Empty(t, r.suppliers.Suppliers)
	require.Empty(t, r.chunks.events, "another module's kind: nothing landed, nothing said")

	require.NoError(t, r.handle(t, r.release(bulkimport.KindSuppliers, imp, command.ImportSupplierRow{Key: "S1", Name: "Landed Co", Kind: "Packing", State: "27"})))
	require.Len(t, r.suppliers.Suppliers, 1)
	require.Len(t, r.chunks.events, 1)
	ev, ok := r.chunks.events[0].(integrationevents.SuppliersImportedV1)
	require.True(t, ok)
	require.True(t, ev.Retry)
	require.Equal(t, imp, ev.ImportID)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindSuppliers, bulkimport.KindOpeningPayables}, ev.CascadeKinds, "the release's cascade, kinds the product knows")

	require.NoError(t, r.handle(t, r.release(bulkimport.KindOpeningPayables, imp,
		command.ImportOpeningPayableRow{Key: "B1", PartyKey: "S1", BillNumber: "INV-1", BillDate: "2026-10-01", OpenAmount: "100"})))
	require.Len(t, r.payables.Store, 1, "the opening payable that waited for supplier S1 lands")
}

// A redelivery of the release lands nothing twice, and is the same chunk to the import log.
func TestHeldRowsReleased_RedeliveryLandsNothingTwice(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	ev := r.release(bulkimport.KindSuppliers, uuid.New(), command.ImportSupplierRow{Key: "S1", Name: "Landed Co", Kind: "Packing", State: "27"})

	require.NoError(t, r.handle(t, ev))
	require.NoError(t, r.handle(t, ev))
	require.Len(t, r.suppliers.Suppliers, 1)
	require.Len(t, r.chunks.events, 2)
	first, second := r.chunks.events[0].(integrationevents.SuppliersImportedV1), r.chunks.events[1].(integrationevents.SuppliersImportedV1)
	require.Equal(t, first.ChunkID, second.ChunkID, "derived from the release, so the log counts the chunk once")
	require.NotEqual(t, uuid.Nil, first.ChunkID)
	require.Equal(t, 1, first.Created)
	require.Equal(t, 1, second.AlreadyThere)
	require.Zero(t, second.Created)
}

// A row the inbox no longer holds open at the version released is acknowledged, not retried forever; a
// release for another company's envelope is refused outright.
func TestHeldRowsReleased_AStaleRowIsAcknowledged(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	ev := r.release(bulkimport.KindSuppliers, uuid.New(), command.ImportSupplierRow{Key: "S1", Name: "Stale Co", Kind: "Packing", State: "27"})
	v := r.held[ev.Rows[0].RowID]
	v.Version = 3
	r.held[ev.Rows[0].RowID] = v
	require.NoError(t, r.handle(t, ev))
	require.Empty(t, r.suppliers.Suppliers)

	other := r.release(bulkimport.KindSuppliers, uuid.New(), command.ImportSupplierRow{Key: "S2", Name: "Other Co", Kind: "Packing", State: "27"})
	require.Error(t, r.sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), other))
	require.Empty(t, r.suppliers.Suppliers)
}

// One stale row of a released group does not block the rest: the open row lands, the one edited since
// (version 3) is skipped. A group of only stale rows lands nothing and records no chunk.
func TestHeldRowsReleased_AStaleRowDoesNotBlockTheRest(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	imp := uuid.New()
	stale := r.release(bulkimport.KindSuppliers, imp, command.ImportSupplierRow{Key: "S1", Name: "Stale Co", Kind: "Packing", State: "27"})
	fresh := r.release(bulkimport.KindSuppliers, imp, command.ImportSupplierRow{Key: "S2", Name: "Fresh Co", Kind: "Packing", State: "27"})
	v := r.held[stale.Rows[0].RowID]
	v.Version = 3
	r.held[stale.Rows[0].RowID] = v

	both := *fresh
	both.Rows = append([]importsevents.ReleasedRow{stale.Rows[0]}, fresh.Rows...)
	require.NoError(t, r.handle(t, &both))
	require.Len(t, r.suppliers.Suppliers, 1, "the fresh row lands")
	require.Len(t, r.chunks.events, 1)
	ev := r.chunks.events[0].(integrationevents.SuppliersImportedV1)
	require.Len(t, ev.Retried, 1, "only the row that was retried is reported")
	require.Equal(t, fresh.Rows[0].RowID, ev.Retried[0].RowID)
	warns := warnLines(r.logs)
	require.Len(t, warns, 1, "one Warn per skipped row")
	require.Contains(t, warns[0], "a released row was left in the inbox")
	require.Contains(t, warns[0], stale.Rows[0].RowID.String())

	only := *stale
	require.NoError(t, r.handle(t, &only))
	require.Len(t, r.suppliers.Suppliers, 1)
	require.Len(t, r.chunks.events, 1, "all stale: no chunk recorded")
	require.Len(t, warnLines(r.logs), 2, "the all-stale release warns once more, for its one row")
}

// A row that is not the release's to land (the inbox holds none) fails the release: it is returned to be
// retried and dead-lettered, never acknowledged as stale. A release of a kind outside its own cascade is
// refused for good (NonRetryable).
func TestHeldRowsReleased_AnAbsentRowOrAKindOutsideTheCascadeIsAnError(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	absent := r.release(bulkimport.KindSuppliers, uuid.New(), command.ImportSupplierRow{Key: "S1", Name: "Gone Co", Kind: "Packing", State: "27"})
	delete(r.held, absent.Rows[0].RowID)
	err := r.handle(t, absent)
	require.ErrorIs(t, err, bulkimport.ErrReleasedRowAbsent)
	require.False(t, messaging.IsNonRetryable(err), "retried, then dead-lettered")
	require.Empty(t, r.suppliers.Suppliers)
	require.Empty(t, r.chunks.events, "no chunk recorded")

	outside := r.release(bulkimport.KindSuppliers, uuid.New(), command.ImportSupplierRow{Key: "S2", Name: "Out Co", Kind: "Packing", State: "27"})
	outside.CascadeKinds = []string{string(bulkimport.KindOpeningPayables)}
	err = r.handle(t, outside)
	require.ErrorIs(t, err, bulkimport.ErrReleaseOutsideCascade)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, r.suppliers.Suppliers)
	require.Empty(t, r.chunks.events, "no chunk recorded")
}

// warnLines are the Warn-level records a JSON log holds, one per line.
func warnLines(b *bytes.Buffer) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if strings.Contains(l, `"level":"WARN"`) {
			out = append(out, l)
		}
	}
	return out
}

type noMoneyLock struct{}

func (noMoneyLock) LockMoney(context.Context, tenancy.ID, string) error { return nil }
