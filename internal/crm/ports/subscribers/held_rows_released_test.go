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
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

type heldRows map[uuid.UUID]bulkimport.HeldRowView

func (h heldRows) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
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

var releaseAt = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

type releaseRig struct {
	sub    *subscribers.HeldRowsReleasedSubscriber
	held   heldRows
	leads  *crmleadtest.FakeRepository
	chunks *chunkLog
	tid    uuid.UUID
	logs   *bytes.Buffer
}

func newReleaseRig() *releaseRig {
	r := &releaseRig{held: heldRows{}, leads: crmleadtest.NewFakeRepository(), chunks: &chunkLog{}, tid: uuid.New(), logs: &bytes.Buffer{}}
	h := command.NewImportCustomersHandler(crmleadtest.InlineTenantUoW{}, r.leads, r.leads, r.held, r.chunks,
		func() time.Time { return releaseAt }, func() crmlead.ID { return crmlead.ID(uuid.NewString()) }, uuid.New)
	r.sub = subscribers.NewHeldRowsReleasedSubscriber(h, slog.New(slog.NewJSONHandler(r.logs, nil)))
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
		CascadeKinds: []string{string(kind), "nonsense"},
		Rows:         []importsevents.ReleasedRow{{RowID: id, Version: 2, Payload: payload}}, OccurredAtUTC: releaseAt}
}

func (r *releaseRig) handle(t *testing.T, ev *importsevents.HeldRowsReleasedV1) error {
	t.Helper()
	return r.sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(r.tid.String())), ev)
}

func aCustomer(key, name string) command.ImportCustomerRow {
	return command.ImportCustomerRow{Key: key, Name: name, Phone: "9829012345", Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan"}
}

// The kind CRM owns lands here, under the import that held it; another module's kind is none of its business.
func TestHeldRowsReleased_LandsOnlyCustomers(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	imp := uuid.New()

	require.NoError(t, r.handle(t, r.release(bulkimport.KindProducts, imp, map[string]string{"source_key": "P1", "name": "Tablet"})))
	require.Empty(t, r.chunks.events, "another module's kind: nothing landed, nothing said")

	require.NoError(t, r.handle(t, r.release(bulkimport.KindCustomers, imp, aCustomer("C1", "Sharma Medicals"))))
	require.Len(t, r.chunks.events, 1)
	ev, ok := r.chunks.events[0].(integrationevents.CustomersImportedV1)
	require.True(t, ok)
	require.True(t, ev.Retry)
	require.Equal(t, imp, ev.ImportID)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindCustomers}, ev.CascadeKinds, "the release's cascade, kinds the product knows")
	require.Len(t, ev.LeadIDs, 1)
}

// A redelivery lands nothing twice, and is the same chunk to the import log.
func TestHeldRowsReleased_RedeliveryLandsNothingTwice(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	ev := r.release(bulkimport.KindCustomers, uuid.New(), aCustomer("C1", "Sharma Medicals"))

	require.NoError(t, r.handle(t, ev))
	require.NoError(t, r.handle(t, ev))
	require.Len(t, r.chunks.events, 2)
	first, second := r.chunks.events[0].(integrationevents.CustomersImportedV1), r.chunks.events[1].(integrationevents.CustomersImportedV1)
	require.Equal(t, first.ChunkID, second.ChunkID)
	require.NotEqual(t, uuid.Nil, first.ChunkID)
	require.Equal(t, 1, first.Created)
	require.Equal(t, 1, second.AlreadyThere)
	require.Zero(t, second.Created)
	require.Empty(t, second.LeadIDs, "the second delivery lands no lead")
}

// One stale row of a released group does not block the rest; a group of only stale rows records no chunk;
// a release under another company's envelope is refused outright.
func TestHeldRowsReleased_AStaleRowDoesNotBlockTheRest(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	imp := uuid.New()
	stale := r.release(bulkimport.KindCustomers, imp, aCustomer("C1", "Stale Co"))
	fresh := r.release(bulkimport.KindCustomers, imp, aCustomer("C2", "Fresh Co"))
	v := r.held[stale.Rows[0].RowID]
	v.Version = 3
	r.held[stale.Rows[0].RowID] = v

	both := *fresh
	both.Rows = append([]importsevents.ReleasedRow{stale.Rows[0]}, fresh.Rows...)
	require.NoError(t, r.handle(t, &both))
	require.Len(t, r.chunks.events, 1)
	ev := r.chunks.events[0].(integrationevents.CustomersImportedV1)
	require.Len(t, ev.Retried, 1, "only the row that was retried is reported")
	require.Equal(t, fresh.Rows[0].RowID, ev.Retried[0].RowID)
	warns := warnLines(r.logs)
	require.Len(t, warns, 1, "one Warn per skipped row")
	require.Contains(t, warns[0], "a released row was left in the inbox")
	require.Contains(t, warns[0], stale.Rows[0].RowID.String())

	only := *stale
	require.NoError(t, r.handle(t, &only))
	require.Len(t, r.chunks.events, 1, "all stale: no chunk recorded")
	require.Len(t, warnLines(r.logs), 2, "the all-stale release warns once more, for its one row")

	mismatch := r.sub.Handle(tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString())), fresh)
	require.Error(t, mismatch)
	require.True(t, messaging.IsNonRetryable(mismatch), "another company's envelope is refused for good")
}

// A row the inbox does not hold fails the release (retried, then dead-lettered); a kind outside its cascade
// is refused for good.
func TestHeldRowsReleased_AnAbsentRowOrAKindOutsideTheCascadeIsAnError(t *testing.T) {
	t.Parallel()
	r := newReleaseRig()
	absent := r.release(bulkimport.KindCustomers, uuid.New(), aCustomer("C1", "Gone Co"))
	delete(r.held, absent.Rows[0].RowID)
	err := r.handle(t, absent)
	require.ErrorIs(t, err, bulkimport.ErrReleasedRowAbsent)
	require.False(t, messaging.IsNonRetryable(err))
	require.Empty(t, r.chunks.events)

	outside := r.release(bulkimport.KindCustomers, uuid.New(), aCustomer("C2", "Out Co"))
	outside.CascadeKinds = []string{string(bulkimport.KindSuppliers)}
	err = r.handle(t, outside)
	require.ErrorIs(t, err, bulkimport.ErrReleaseOutsideCascade)
	require.True(t, messaging.IsNonRetryable(err))
	require.Empty(t, r.chunks.events)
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
