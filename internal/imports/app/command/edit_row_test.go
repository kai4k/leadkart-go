package command_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// EditRow changes an open row's payload and nothing else: the row stays open (the owning module's
// retry lands it), at the next version.

func (r *inboxRig) editRow(t *testing.T, id inbox.ID, payload string, may func(bulkimport.Kind) bool) error {
	t.Helper()
	h := command.NewEditRowHandler(r.uow, r.rows, func() time.Time { return at })
	return h.Handle(t.Context(), command.EditRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: may,
		RowID: id, Version: int64(r.row(t, id).Version()), Payload: json.RawMessage(payload)})
}

func TestEditRow_KeepsAValidSourceKey(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	before := r.row(t, p9Row).Version()
	require.NoError(t, r.editRow(t, p9Row, `{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`, all))

	got := r.row(t, p9Row)
	require.Equal(t, inbox.StatusOpen, got.Status(), "an edit lands nothing")
	require.Equal(t, before+1, got.Version())
	require.JSONEq(t, `{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`, string(got.Payload()))
	require.Empty(t, r.calls, "no lander runs")
}

func TestEditRow_KeylessRowNamesItsKey(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	keyless := inbox.ID("0190d000-0000-7000-8000-0000000000ee")
	r.hold(t, keyless, "products", "", `{"name":"NO KEY","source_key":""}`, []inbox.Reason{{Code: "required", Field: "source_key"}}, nil)

	err := r.editRow(t, keyless, `{"name":"NO KEY","source_key":""}`, all)
	pe, ok := errors.AsType[*command.PayloadError](err)
	require.True(t, ok, "a keyless row must name a key: %v", err)
	require.Equal(t, bulkimport.FieldSourceKey, pe.Field)

	require.NoError(t, r.editRow(t, keyless, `{"name":"NO KEY","source_key":"P77"}`, all))
	require.Equal(t, "P77", r.row(t, keyless).SourceKey())
}

func TestEditRow_RepeatingAnOpenTwinNamesIt(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	other := inbox.ID("0190d000-0000-7000-8000-0000000000ef")
	r.hold(t, other, "products", "P9", `{"name":"OTHER","source_key":"P9"}`, []inbox.Reason{{Code: "invalid", Field: "name"}}, nil)

	err := r.editRow(t, other, `{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500"}`, all)
	require.ErrorIs(t, err, inbox.ErrOpenTwin)
	te, ok := errors.AsType[*inbox.OpenTwinError](err)
	require.True(t, ok)
	require.Equal(t, p9Row, te.TwinID)
}

func TestEditRow_RefusesANonStringMember(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	for _, body := range []string{`{"source_key":"P9","mrp":12.5}`, `{"source_key":"P9","name":null}`, `{"source_key":"P9","a":{"b":"c"}}`, `["P9"]`} {
		err := r.editRow(t, p9Row, body, all)
		pe, ok := errors.AsType[*command.PayloadError](err)
		require.True(t, ok, "%s: %v", body, err)
		require.Equal(t, bulkimport.CodeInvalid, pe.Code, body)
	}
	require.Equal(t, 0, r.row(t, p9Row).Version())
}

func TestEditRow_RowsOfAKindTheCallerMayNotImportAreNotFound(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	err := r.editRow(t, p9Row, `{"source_key":"P9"}`, func(bulkimport.Kind) bool { return false })
	require.ErrorIs(t, err, inbox.ErrNotFound)
}
