package command_test

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
)

// The retry and dismissal of inbox rows over the in-memory fakes. A fake lander stands in for each
// kind's handler: it answers the outcome its decide gives a payload and, as the kind's ledger claim
// does, resolves the open rows of the keys it lands. The real claim inside a real transaction is
// pinned by internal/imports/adapters' inbox integration tests.

// The dismissal of inbox rows over the in-memory fakes. A row's retry is its owning module's route
// (design 2026-12-12 §4.2.3), tested there.

var (
	p9Row = inbox.ID("0190d000-0000-7000-8000-000000000009")
	b1Row = inbox.ID("0190d000-0000-7000-8000-0000000000b1")
	p9Rec = "0190e000-0000-7000-8000-000000000009"
	b1Rec = "0190e000-0000-7000-8000-0000000000b1"
)

type inboxRig struct {
	rows    *inboxtest.FakeRepository
	log     *importlogtest.FakeRepository
	uow     tenantUoW
	dismiss command.DismissRowHandler
}

// newInboxRig holds product P9 (to fix: its SKU clashes) and batch B1 waiting for products/P9, both
// held by importID; the import's log line names its file.
func newInboxRig(t *testing.T) *inboxRig {
	t.Helper()
	r := &inboxRig{rows: inboxtest.NewFakeRepository(), log: importlogtest.NewFakeRepository()}
	r.uow = tenantUoW{tenants: new([]string)}
	r.dismiss = command.NewDismissRowHandler(r.uow, r.rows, func() time.Time { return at })
	r.log.Seed(importlog.UnmarshalFromDB(tenantA, importlog.ID(importID.String()), "products", "nemo.xlsx",
		importlog.Actor{MembershipID: membership.ID(actor.String())}, at, at, 0, 2, importlog.StatusDone))
	r.hold(t, p9Row, "products", "P9", `{"name":"NEMOCIN 500 INJ","sku":"NEM500","source_key":"P9"}`,
		[]inbox.Reason{{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: p9Rec}}, nil)
	parent := &inbox.Ref{Kind: "products", SourceKey: "P9"}
	r.hold(t, b1Row, "batches", "B1", `{"batch_number":"NB1","product_key":"P9","source_key":"B1"}`,
		[]inbox.Reason{{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: parent}}, parent)
	return r
}

func (r *inboxRig) hold(t *testing.T, id inbox.ID, kind, key, payload string, reasons []inbox.Reason, waitingFor *inbox.Ref) {
	t.Helper()
	sum := sha256.Sum256([]byte(payload))
	row, err := inbox.NewRow(inbox.NewRowInput{ID: id, TenantID: tenantA, ImportID: importID.String(), Kind: kind, SourceKey: key,
		Payload: []byte(payload), Fingerprint: sum[:], Reasons: reasons, WaitingFor: waitingFor,
		Actor: importlog.Actor{MembershipID: membership.ID(actor.String())}, Now: at})
	require.NoError(t, err)
	_, err = r.rows.AddMany(t.Context(), row)
	require.NoError(t, err)
}

func (r *inboxRig) row(t *testing.T, id inbox.ID) *inbox.Row {
	t.Helper()
	got, err := r.rows.GetByID(t.Context(), tenantA, id)
	require.NoError(t, err)
	return got
}

func all(bulkimport.Kind) bool { return true }

func (r *inboxRig) dismissRow(t *testing.T, id inbox.ID, reason string, may func(bulkimport.Kind) bool) error {
	t.Helper()
	return r.dismiss.Handle(t.Context(), command.DismissRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: may,
		RowID: id, Version: int64(r.row(t, id).Version()), Reason: reason})
}

func TestDismissRow_KeepsTheRowAndTurnsChildrenToParentDismissed(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	require.NoError(t, r.dismissRow(t, p9Row, "  Duplicate of NEMOCIN 500 ", all))

	p9 := r.row(t, p9Row)
	require.Equal(t, inbox.StatusDismissed, p9.Status())
	require.Equal(t, "Duplicate of NEMOCIN 500", p9.DismissReason())
	require.Equal(t, importlog.Actor{MembershipID: membership.ID(actor.String())}, p9.DismissedBy())
	b1 := r.row(t, b1Row)
	require.Equal(t, inbox.StatusOpen, b1.Status())
	require.Equal(t, []inbox.Reason{{Code: inbox.CodeParentDismissed, Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}, b1.Reasons())
	require.ErrorIs(t, r.dismissRow(t, p9Row, "again", all), inbox.ErrClosed)
}

func TestDismissRow_Refusals(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	err := r.dismissRow(t, p9Row, " ", all)
	he, ok := errors.AsType[*humantext.Error](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, humantext.CodeRequired, he.WireCode())
	require.ErrorIs(t, r.dismissRow(t, p9Row, "x", func(bulkimport.Kind) bool { return false }), inbox.ErrNotFound)
	err = r.dismiss.Handle(t.Context(), command.DismissRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: all,
		RowID: p9Row, Version: 9, Reason: "x"})
	require.ErrorIs(t, err, inbox.ErrVersionConflict)
	require.Equal(t, inbox.StatusOpen, r.row(t, p9Row).Status())
	require.Equal(t, bulkimport.CodeWaitingFor, r.row(t, b1Row).Reasons()[0].Code)
}
