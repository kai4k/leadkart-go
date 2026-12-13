//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0081, design 2026-12-12 §4.2.3): the Import inbox's row edit
// against real Postgres under RLS, through the shipped EditRow command and the inbox repository: an
// edit that repeats another open row is ErrOpenTwin (the open-twin index), and a claim of an
// incomplete row resolves its inbox row incomplete. A row's retry is its owning module's route.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:no-synctest — real Postgres round trips; virtual time cannot model them.
//
// arch-test:parallel-safe — every test mints FRESH tenant and import ids and every table is
// RLS-scoped, so tests are isolated by tenant.

package adapters_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

func everyKind(bulkimport.Kind) bool { return true }

// An edit that makes the row the same as another open row of the inbox (same kind, key and payload)
// is refused by the open-twin index as inbox.ErrOpenTwin, never a 500.
func TestInbox_AnEditRepeatingAnOpenRowIsErrOpenTwin(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	edit := command.NewEditRowHandler(r.rows, func() time.Time { return t0.Add(time.Hour) })
	imp := uuid.NewString()
	r.holdRows(t, imp, bulkimport.KindSuppliers, held("S1", `{"source_key":"S1","name":"Acme"}`), held("S1", `{"source_key":"S1","name":"Acme Labs"}`))
	open := r.open(t, bulkimport.KindSuppliers, "S1")
	require.Len(t, open, 2)
	row, twin := open[0], open[1]
	err := edit.Handle(t.Context(), command.EditRow{TenantID: r.tid, Actor: r.actor, May: everyKind,
		RowID: row.ID(), Version: int64(row.Version()), Payload: json.RawMessage(twin.Payload())})
	require.ErrorIs(t, err, inbox.ErrOpenTwin)
	te, ok := errors.AsType[*inbox.OpenTwinError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, twin.ID(), te.TwinID, "the answer names the open row the edit repeats")
	require.Len(t, r.open(t, bulkimport.KindSuppliers, "S1"), 2, "nothing kept")
}

// A kind's claim of an incomplete row resolves its inbox row incomplete, not created.
func TestInbox_AnIncompleteClaimResolvesIncomplete(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	r.holdRows(t, uuid.NewString(), bulkimport.KindSuppliers, held("S2", `{"source_key":"S2","name":"Acme"}`))
	row := r.open(t, bulkimport.KindSuppliers, "S2")[0]
	record := uuid.NewString()
	require.NoError(t, r.applyChunk(t, uuid.NewString(), bulkimport.KindSuppliers,
		[]bulkimport.Claim{{SourceKey: "S2", RecordID: record, Incomplete: true}}, nil))
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.Equal(t, record, got.RecordID())
	require.Equal(t, inbox.LandedIncomplete, got.ResolvedState())
}

// An edit keeps its editor and time on the row (ADR 0087): the operator here, whose person id lands in
// edited_by_operator_person_id; the row read back names them and never a membership. A row never
// edited has no editor.
func TestInbox_AnEditKeepsItsEditor(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	at := t0.Add(2 * time.Hour)
	edit := command.NewEditRowHandler(r.rows, func() time.Time { return at })
	r.holdRows(t, uuid.NewString(), bulkimport.KindSuppliers, held("S3", `{"source_key":"S3","name":"Acme"}`))
	row := r.open(t, bulkimport.KindSuppliers, "S3")[0]
	require.True(t, row.EditedAt().IsZero(), "a held row has no editor")
	require.NoError(t, edit.Handle(t.Context(), command.EditRow{TenantID: r.tid, Actor: r.actor, May: everyKind,
		RowID: row.ID(), Version: int64(row.Version()), Payload: json.RawMessage(`{"source_key":"S3","name":"Acme Labs"}`)}))
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, r.actor.OperatorPersonID.String(), string(got.EditedBy().OperatorPersonID))
	require.True(t, got.EditedBy().MembershipID.IsZero())
	require.True(t, at.Equal(got.EditedAt()), "edited at %v", got.EditedAt())
}
