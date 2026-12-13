package inboxtest_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
)

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func row(t *testing.T, id, importID string, reasons []inbox.Reason, waitingFor *inbox.Ref, at time.Time) *inbox.Row {
	t.Helper()
	r, err := inbox.NewRow(inbox.NewRowInput{
		ID: inbox.ID(id), TenantID: tenant.ID("0190a000-0000-7000-8000-00000000000a"), ImportID: importID,
		Kind: "batches", SourceKey: "B1", Payload: []byte(`{"source_key":"B1"}`),
		Fingerprint: bytes.Repeat([]byte{1}, inbox.FingerprintBytes), Reasons: reasons, WaitingFor: waitingFor,
		Actor: importlog.Actor{OperatorPersonID: importlog.PersonID("0190a000-0000-7000-8000-0000000000ff")}, Now: at,
	})
	require.NoError(t, err)
	return r
}

// The fake leaves an open twin as it is when a row is added again, as the adapter's ON CONFLICT DO NOTHING
// (inbox.sql InsertInboxRows) does; the refresh is the aggregate's HeldAgain through UpdateByIDs.
func TestFakeRepository_AddManyLeavesATwinAndHeldAgainRefreshesIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := inboxtest.NewFakeRepository()
	waiting := []inbox.Reason{{Code: "waiting_for", Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}
	first := row(t, "0190d000-0000-7000-8000-000000000001", "0190b000-0000-7000-8000-000000000001",
		waiting, &inbox.Ref{Kind: "products", SourceKey: "P9"}, t0.Add(time.Hour))
	added, err := f.AddMany(ctx, first)
	require.NoError(t, err)
	require.Equal(t, 1, added)

	clash := []inbox.Reason{{Code: "clashes_with", Field: "batch_number", RecordID: "r7"}}
	again := row(t, "0190d000-0000-7000-8000-000000000002", "0190b000-0000-7000-8000-000000000002", clash, nil, t0)
	twins, err := f.ListOpenTwins(ctx, first.TenantID(), []*inbox.Row{again})
	require.NoError(t, err)
	require.Len(t, twins, 1)
	require.Equal(t, first.ID(), twins[0].ID())
	added, err = f.AddMany(ctx, again)
	require.NoError(t, err)
	require.Zero(t, added)
	require.Equal(t, 1, f.Len())

	require.NoError(t, f.UpdateByIDs(ctx, first.TenantID(), []inbox.ID{first.ID()}, func(r *inbox.Row) (bool, error) {
		return true, r.HeldAgain(again.ImportID(), again.Reasons(), again.WaitingFor(), t0)
	}))
	got, err := f.GetByID(ctx, first.TenantID(), first.ID())
	require.NoError(t, err)
	require.Equal(t, clash, got.Reasons())
	require.Nil(t, got.WaitingFor())
	require.Equal(t, "0190b000-0000-7000-8000-000000000002", got.LastImportID())
	require.Equal(t, "0190b000-0000-7000-8000-000000000001", got.ImportID())
	require.Equal(t, 1, got.Version())
}

// An edit that makes an open row the twin of another is refused, as the open-twin unique index refuses
// it; the children of a parent read in every status, oldest first.
func TestFakeRepository_KeepsOneOpenTwinAndListsEveryChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := inboxtest.NewFakeRepository()
	parent := &inbox.Ref{Kind: "products", SourceKey: "P9"}
	waiting := []inbox.Reason{{Code: "waiting_for", Ref: parent}}
	older := row(t, "0190d000-0000-7000-8000-000000000001", "0190b000-0000-7000-8000-000000000001", waiting, parent, t0)
	newer, err := inbox.NewRow(inbox.NewRowInput{ID: "0190d000-0000-7000-8000-000000000002", TenantID: older.TenantID(),
		ImportID: older.ImportID(), Kind: "batches", SourceKey: "B1", Payload: []byte(`{"source_key":"B1","mrp":"x"}`),
		Fingerprint: bytes.Repeat([]byte{2}, inbox.FingerprintBytes), Reasons: waiting, WaitingFor: parent,
		Actor: older.CreatedBy(), Now: t0.Add(time.Minute)})
	require.NoError(t, err)
	_, err = f.AddMany(ctx, older, newer)
	require.NoError(t, err)

	err = f.UpdateByID(ctx, newer.TenantID(), newer.ID(), func(r *inbox.Row) (bool, error) {
		return true, r.Edit(older.Payload(), older.Fingerprint(), "B1", importlog.Actor{OperatorPersonID: importlog.PersonID("0190a000-0000-7000-8000-0000000000ff")}, t0.Add(time.Hour))
	})
	require.ErrorIs(t, err, inbox.ErrOpenTwin)

	require.NoError(t, f.UpdateByID(ctx, older.TenantID(), older.ID(), func(r *inbox.Row) (bool, error) {
		return true, r.Resolve("0190e000-0000-7000-8000-000000000001", inbox.LandedCreated, t0.Add(time.Hour))
	}))
	children, err := f.ListWaitingOn(ctx, older.TenantID(), *parent, []string{"batches"}, 10)
	require.NoError(t, err)
	require.Len(t, children, 2)
	require.Equal(t, []inbox.ID{older.ID(), newer.ID()}, []inbox.ID{children[0].ID(), children[1].ID()})
	require.Equal(t, inbox.StatusResolved, children[0].Status())
}
