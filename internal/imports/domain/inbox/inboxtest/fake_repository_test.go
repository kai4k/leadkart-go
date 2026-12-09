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

// The fake refreshes an open twin exactly as the adapter's upsert (inbox.sql UpsertInboxRows) does:
// the later hold's reasons, parent and import; updated_at the later of the two; version + 1.
func TestFakeRepository_RefreshesATwinAsTheUpsertDoes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := inboxtest.NewFakeRepository()
	waiting := []inbox.Reason{{Code: "waiting_for", Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}
	first := row(t, "0190d000-0000-7000-8000-000000000001", "0190b000-0000-7000-8000-000000000001",
		waiting, &inbox.Ref{Kind: "products", SourceKey: "P9"}, t0.Add(time.Hour))
	added, err := f.AddOrRefreshTwins(ctx, first)
	require.NoError(t, err)
	require.Equal(t, 1, added)

	clash := []inbox.Reason{{Code: "clashes_with", Field: "batch_number", RecordID: "r7"}}
	again := row(t, "0190d000-0000-7000-8000-000000000002", "0190b000-0000-7000-8000-000000000002", clash, nil, t0)
	added, err = f.AddOrRefreshTwins(ctx, again)
	require.NoError(t, err)
	require.Zero(t, added)
	require.Equal(t, 1, f.Len())

	got, err := f.GetByID(ctx, first.TenantID(), first.ID())
	require.NoError(t, err)
	require.Equal(t, clash, got.Reasons())
	require.Nil(t, got.WaitingFor())
	require.Equal(t, "0190b000-0000-7000-8000-000000000002", got.LastImportID())
	require.Equal(t, "0190b000-0000-7000-8000-000000000001", got.ImportID())
	require.Equal(t, t0.Add(time.Hour), got.UpdatedAt(), "GREATEST(updated_at, the hold's time)")
	require.Equal(t, 1, got.Version())
}
