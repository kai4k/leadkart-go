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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

type releaseUoW struct{}

func (releaseUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

type releaseOutbox struct{ events []integrationevents.Event }

func (o *releaseOutbox) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	o.events = append(o.events, evs...)
	return nil
}

type releaseCustomers map[string]string

func (c releaseCustomers) CustomersByKey(_ context.Context, _ tenant.ID, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range keys {
		if id, ok := c[k]; ok {
			out[k] = id
		}
	}
	return out, nil
}

type releaseHeld map[uuid.UUID]bulkimport.HeldRowView

func (h releaseHeld) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	if v, ok := h[id]; ok {
		return v, nil
	}
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

const (
	releaseTenant = "01923400-0000-7000-8000-aaaaaaaa0001"
	releaseLead   = "01923400-0000-7000-8000-eeeeeeee0001"
)

type releaseWorld struct {
	sub      *subscribers.HeldRowsReleasedSubscriber
	accounts *customeraccounttest.FakeRepository
	outbox   *releaseOutbox
	held     releaseHeld
	logs     *bytes.Buffer
	importID uuid.UUID
	row      uuid.UUID
}

func newReleaseWorld(t *testing.T) *releaseWorld {
	t.Helper()
	w := &releaseWorld{accounts: customeraccounttest.NewFakeRepository(), outbox: &releaseOutbox{}, held: releaseHeld{},
		importID: uuid.New(), row: uuid.New()}
	w.held[w.row] = bulkimport.HeldRowView{RowID: w.row, ImportID: w.importID, Kind: bulkimport.KindCustomerAccounts, SourceKey: "C1", Version: 2, Open: true,
		Payload: json.RawMessage(`{"source_key":"C1","credit_limit":"500","terms_days":"30"}`)}
	at := func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }
	accounts := command.NewImportCustomerAccountsHandler(releaseUoW{}, releaseCustomers{"C1": releaseLead}, w.accounts, w.held, w.outbox, at, uuid.New)
	// opening receivables are never reached by these releases: their handler is built over empty fakes
	receivables := command.ImportOpeningReceivablesHandler{}
	w.logs = &bytes.Buffer{}
	w.sub = subscribers.NewHeldRowsReleasedSubscriber(&accounts, &receivables, slog.New(slog.NewJSONHandler(w.logs, nil)))
	return w
}

func (w *releaseWorld) release(t *testing.T, kind bulkimport.Kind, release uuid.UUID, rows ...importsevents.ReleasedRow) (context.Context, *importsevents.HeldRowsReleasedV1) {
	tid := uuid.MustParse(releaseTenant)
	t.Helper()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(releaseTenant))
	return ctx, &importsevents.HeldRowsReleasedV1{ReleaseID: release, TenantIDClaim: tid, ImportID: w.importID, Kind: string(kind),
		Actor: bulkimport.Actor{MembershipID: uuid.New()}, CascadeKinds: []string{"customer_accounts", "opening_receivables", "nonsense"}, Rows: rows}
}

// The release names every module's kind; Orders lands its own and leaves the rest to their owners.
func TestHeldRowsReleased_LandsOnlyOrdersKinds(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	row := importsevents.ReleasedRow{RowID: w.row, Version: 2, SourceKey: "C1"}

	ctx, other := w.release(t, bulkimport.KindOpeningPayables, uuid.New(), row)
	require.NoError(t, w.sub.Handle(ctx, other))
	require.Empty(t, w.outbox.events, "another module's kind lands nothing here")

	ctx, mine := w.release(t, bulkimport.KindCustomerAccounts, uuid.New(), row)
	require.NoError(t, w.sub.Handle(ctx, mine))
	require.Len(t, w.accounts.Registered(), 1)
	evt, ok := w.outbox.events[0].(integrationevents.CustomerAccountsImportedV1)
	require.True(t, ok)
	require.True(t, evt.Retry)
	require.Equal(t, w.importID, evt.ImportID, "the row lands under the import that held it")
	require.Equal(t, []bulkimport.Kind{bulkimport.KindCustomerAccounts, bulkimport.KindOpeningReceivables}, evt.CascadeKinds, "an unknown kind is dropped")

	// a release of a kind its own cascade does not cover lands nothing and is dead-lettered
	ctx, uncovered := w.release(t, bulkimport.KindCustomerAccounts, uuid.New(), row)
	uncovered.CascadeKinds = []string{"opening_receivables"}
	before := len(w.outbox.events)
	err := w.sub.Handle(ctx, uncovered)
	require.ErrorIs(t, err, bulkimport.ErrReleaseOutsideCascade)
	require.True(t, messaging.IsNonRetryable(err), "a redelivery cannot cure it: the dead letter and the poison alert")
	require.Len(t, w.outbox.events, before, "a kind outside the release's cascade kinds is not retried")

	// a payload that names another tenant than the envelope is refused outright
	ctx, forged := w.release(t, bulkimport.KindCustomerAccounts, uuid.New(), row)
	forged.TenantIDClaim = uuid.New()
	require.Error(t, w.sub.Handle(ctx, forged))
}

// A redelivery of one release lands nothing twice and is the same chunk to the import log; a row edited
// since the release stays in the inbox while the others land.
func TestHeldRowsReleased_RedeliveryLandsNothingTwice(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	stale := uuid.New()
	w.held[stale] = bulkimport.HeldRowView{RowID: stale, ImportID: w.importID, Kind: bulkimport.KindCustomerAccounts, SourceKey: "C2", Version: 5, Open: true,
		Payload: json.RawMessage(`{"source_key":"C2"}`)}
	ctx, evt := w.release(t, bulkimport.KindCustomerAccounts, uuid.New(),
		importsevents.ReleasedRow{RowID: w.row, Version: 2, SourceKey: "C1"},
		importsevents.ReleasedRow{RowID: stale, Version: 4, SourceKey: "C2"})

	require.NoError(t, w.sub.Handle(ctx, evt))
	require.NoError(t, w.sub.Handle(ctx, evt))

	require.Len(t, w.accounts.Registered(), 1, "one account, however often the release is delivered")
	require.Len(t, w.outbox.events, 2)
	first, second := w.outbox.events[0].(integrationevents.CustomerAccountsImportedV1), w.outbox.events[1].(integrationevents.CustomerAccountsImportedV1)
	require.Equal(t, first.ChunkID, second.ChunkID, "a redelivery is the same chunk")
	require.Len(t, first.Retried, 1, "the row edited since the release is left in the inbox")
	warns := warnLines(w.logs)
	require.Len(t, warns, 2, "one Warn per skipped row per delivery (K-M1): the release was delivered twice")
	for _, w := range warns {
		require.Contains(t, w, "a released row was left in the inbox")
		require.Contains(t, w, stale.String())
	}
	require.Equal(t, bulkimport.StateCreated, first.Retried[0].State)
	require.Equal(t, bulkimport.StateAlreadyThere, second.Retried[0].State)

	// two releases of the same rows are two chunks
	ctx, again := w.release(t, bulkimport.KindCustomerAccounts, uuid.New(), importsevents.ReleasedRow{RowID: w.row, Version: 2, SourceKey: "C1"})
	require.NoError(t, w.sub.Handle(ctx, again))
	require.NotEqual(t, first.ChunkID, w.outbox.events[2].(integrationevents.CustomerAccountsImportedV1).ChunkID)
}

// A release naming a row the inbox does not hold fails closed, and is retried (a redelivery may meet the
// row): it is never acked as stale, and never dead-lettered at once.
func TestHeldRowsReleased_AMissingRowFailsTheReleaseClosed(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	ctx, evt := w.release(t, bulkimport.KindCustomerAccounts, uuid.New(), importsevents.ReleasedRow{RowID: uuid.New(), Version: 1, SourceKey: "C9"})

	err := w.sub.Handle(ctx, evt)
	require.ErrorIs(t, err, bulkimport.ErrReleasedRowAbsent)
	require.False(t, messaging.IsNonRetryable(err))
	require.Empty(t, w.outbox.events)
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
