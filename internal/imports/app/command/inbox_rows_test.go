package command_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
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

var (
	p9Row = inbox.ID("0190d000-0000-7000-8000-000000000009")
	b1Row = inbox.ID("0190d000-0000-7000-8000-0000000000b1")
	s1Row = inbox.ID("0190d000-0000-7000-8000-0000000000c1")
	p9Rec = "0190e000-0000-7000-8000-000000000009"
	b1Rec = "0190e000-0000-7000-8000-0000000000b1"
)

// fakeLander lands payloads by decide; created and incomplete rows resolve their open inbox rows.
type fakeLander struct {
	rows   *inboxtest.FakeRepository
	decide func(payload json.RawMessage) bulkimport.Landed
	calls  *[]command.LandRows
}

func (l fakeLander) Land(ctx context.Context, in command.LandRows) ([]bulkimport.Landed, error) {
	*l.calls = append(*l.calls, in)
	out := make([]bulkimport.Landed, len(in.Payloads))
	for i, p := range in.Payloads {
		out[i] = l.decide(p)
		out[i].Index = i
		if s := out[i].State; s == bulkimport.StateCreated || s == bulkimport.StateIncomplete {
			state := inbox.Landed(s)
			id := out[i].ID
			err := l.rows.UpdateOpenByKeys(ctx, in.TenantID, string(in.Kind), []string{out[i].SourceKey}, func(r *inbox.Row) (bool, error) {
				return true, r.Resolve(id, state, at)
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

type inboxRig struct {
	rows       *inboxtest.FakeRepository
	log        *importlogtest.FakeRepository
	calls      []command.LandRows
	decides    map[bulkimport.Kind]func(json.RawMessage) bulkimport.Landed
	landers    map[bulkimport.Kind]command.RowLander
	uow        tenantUoW
	savepoints *[]string
	retry      command.RetryRowHandler
	dismiss    command.DismissRowHandler
}

// raceOn rebuilds the retry with kind's landings refused as a race.
func (r *inboxRig) raceOn(t *testing.T, kind bulkimport.Kind) {
	t.Helper()
	r.landers[kind] = raceOn{RowLander: r.landers[kind], kind: kind}
	r.retry = command.NewRetryRowHandler(r.uow, r.rows, r.log, r.landers, func() time.Time { return at })
}

func keyOf(p json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(p, &m); err != nil {
		return ""
	}
	s, _ := m["source_key"].(string)
	return s
}

// newInboxRig holds product P9 (to fix: its SKU clashes) and batch B1 waiting for products/P9, both
// held by importID; the import's log line names its file. Products land when their SKU is not
// NEM500, batches always land.
func newInboxRig(t *testing.T) *inboxRig {
	t.Helper()
	r := &inboxRig{rows: inboxtest.NewFakeRepository(), log: importlogtest.NewFakeRepository()}
	r.decides = map[bulkimport.Kind]func(json.RawMessage) bulkimport.Landed{
		bulkimport.KindProducts: func(p json.RawMessage) bulkimport.Landed {
			if bytes.Contains(p, []byte(`"NEM500"`)) {
				return bulkimport.Landed{SourceKey: keyOf(p), State: bulkimport.StateToFix,
					Reasons: []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: p9Rec}}}
			}
			return bulkimport.Landed{SourceKey: keyOf(p), State: bulkimport.StateIncomplete, ID: p9Rec}
		},
		bulkimport.KindBatches: func(p json.RawMessage) bulkimport.Landed {
			return bulkimport.Landed{SourceKey: keyOf(p), State: bulkimport.StateCreated, ID: b1Rec}
		},
	}
	r.landers = map[bulkimport.Kind]command.RowLander{}
	for _, k := range bulkimport.Kinds() {
		if k.LandsPerRow() {
			r.landers[k] = fakeLander{rows: r.rows, calls: &r.calls, decide: func(p json.RawMessage) bulkimport.Landed { return r.decides[k](p) }}
		}
	}
	r.savepoints = new([]string)
	r.uow = tenantUoW{tenants: new([]string), savepoints: r.savepoints}
	uow := r.uow
	r.retry = command.NewRetryRowHandler(uow, r.rows, r.log, r.landers, func() time.Time { return at })
	r.dismiss = command.NewDismissRowHandler(uow, r.rows, func() time.Time { return at })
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
	_, err = r.rows.AddOrRefreshTwins(t.Context(), row)
	require.NoError(t, err)
}

func (r *inboxRig) row(t *testing.T, id inbox.ID) *inbox.Row {
	t.Helper()
	got, err := r.rows.GetByID(t.Context(), tenantA, id)
	require.NoError(t, err)
	return got
}

func all(bulkimport.Kind) bool { return true }

func payload(s string) *json.RawMessage {
	p := json.RawMessage(s)
	return &p
}

func (r *inboxRig) retryRow(t *testing.T, id inbox.ID, p *json.RawMessage, may func(bulkimport.Kind) bool) error {
	t.Helper()
	_, err := r.retry.Handle(t.Context(), command.RetryRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: may,
		RowID: id, Version: int64(r.row(t, id).Version()), Payload: p})
	return err
}

func TestRetryRow_FixedParentUnlocksItsWaitingChildren(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	require.NoError(t, r.retryRow(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`), all))

	p9 := r.row(t, p9Row)
	require.Equal(t, inbox.StatusResolved, p9.Status())
	require.Equal(t, inbox.LandedIncomplete, p9.ResolvedState(), "the claim resolves the row as its record landed")
	require.Equal(t, p9Rec, p9.RecordID())
	require.JSONEq(t, `{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`, string(p9.Payload()))
	b1 := r.row(t, b1Row)
	require.Equal(t, inbox.StatusResolved, b1.Status())
	require.Equal(t, b1Rec, b1.RecordID())

	// one landing per kind and import touched, each under the import that held the rows, its file named
	require.Len(t, r.calls, 2)
	require.Equal(t, bulkimport.KindProducts, r.calls[0].Kind)
	require.Equal(t, bulkimport.KindBatches, r.calls[1].Kind)
	for _, c := range r.calls {
		require.Equal(t, importID, c.ImportID)
		require.Equal(t, "nemo.xlsx", c.FileName)
		require.Equal(t, bulkimport.Actor{MembershipID: actor}, c.Actor)
	}
}

func TestRetryRow_StillToFixKeepsTheRowOpenWithNewReasons(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	r.decides[bulkimport.KindProducts] = func(p json.RawMessage) bulkimport.Landed {
		return bulkimport.Landed{SourceKey: "P9", State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{
			{Code: bulkimport.CodeWaitingFor, Field: "manufacturer_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S1"}}}}
	}
	require.NoError(t, r.retryRow(t, p9Row, nil, all))

	p9 := r.row(t, p9Row)
	require.Equal(t, inbox.StatusOpen, p9.Status())
	require.Equal(t, []inbox.Reason{{Code: bulkimport.CodeWaitingFor, Field: "manufacturer_key", Ref: &inbox.Ref{Kind: "suppliers", SourceKey: "S1"}}}, p9.Reasons())
	require.Equal(t, &inbox.Ref{Kind: "suppliers", SourceKey: "S1"}, p9.WaitingFor())
	require.Equal(t, inbox.StatusOpen, r.row(t, b1Row).Status(), "a parent still to fix unlocks nothing")
	require.Len(t, r.calls, 1)
}

// A row whose key its own import claimed since (a duplicate in the workbook) is already there: the
// retry resolves it with the landed record.
func TestRetryRow_AlreadyThereResolvesTheRow(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	r.decides[bulkimport.KindProducts] = func(json.RawMessage) bulkimport.Landed {
		return bulkimport.Landed{SourceKey: "P9", State: bulkimport.StateAlreadyThere, ID: p9Rec}
	}
	require.NoError(t, r.retryRow(t, p9Row, nil, all))
	p9 := r.row(t, p9Row)
	require.Equal(t, inbox.StatusResolved, p9.Status())
	require.Equal(t, inbox.LandedAlreadyThere, p9.ResolvedState())
	require.Equal(t, inbox.StatusResolved, r.row(t, b1Row).Status(), "a parent already there unlocks its children")
}

func TestRetryRow_SourceKeyIsNotEditable(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	for p, want := range map[string]command.PayloadError{
		`{"source_key":"P10","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`: {Field: "source_key", Code: command.CodeNotEditable},
		`{"name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`:                    {Field: "source_key", Code: command.CodeNotEditable},
		`{"source_key":"P9","name":"NEMO\u0000CIN"}`:                     {Field: "name", Code: bulkimport.CodeInvalidCharacters},
		`["P9"]`: {Field: command.FieldPayload, Code: bulkimport.CodeInvalid},
	} {
		err := r.retryRow(t, p9Row, payload(p), all)
		require.ErrorIs(t, err, command.ErrPayloadInvalid, p)
		pe, ok := errors.AsType[*command.PayloadError](err)
		require.True(t, ok, p)
		require.Equal(t, want, *pe, p)
	}
	require.Empty(t, r.calls)
	require.Equal(t, inbox.StatusOpen, r.row(t, p9Row).Status())
}

// A row held without a usable key may be given one; the key must be one a ledger can hold.
func TestRetryRow_AKeylessRowTakesAValidKey(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	keyless := inbox.ID("0190d000-0000-7000-8000-0000000000ee")
	r.hold(t, keyless, "products", "", `{"name":"NO KEY","source_key":""}`, []inbox.Reason{{Code: "required", Field: "source_key"}}, nil)
	err := r.retryRow(t, keyless, payload(`{"name":"NO KEY","source_key":"K\u0000"}`), all)
	pe, ok := errors.AsType[*command.PayloadError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, command.PayloadError{Field: "source_key", Code: bulkimport.CodeInvalidCharacters}, *pe)

	require.NoError(t, r.retryRow(t, keyless, payload(`{"name":"NO KEY","source_key":"P77"}`), all))
	got := r.row(t, keyless)
	require.Equal(t, "P77", got.SourceKey())
	require.Equal(t, inbox.StatusResolved, got.Status())
}

func TestRetryRow_RefusesAStaleOrClosedRow(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	_, err := r.retry.Handle(t.Context(), command.RetryRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: all,
		RowID: p9Row, Version: 7})
	require.ErrorIs(t, err, inbox.ErrVersionConflict)

	require.NoError(t, r.retryRow(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`), all))
	require.ErrorIs(t, r.retryRow(t, p9Row, nil, all), inbox.ErrClosed)
}

// A row of a kind the caller may not import is not theirs to see: not found.
func TestRetryRow_ARowOfAKindTheCallerMayNotImportIsNotFound(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	onlySuppliers := func(k bulkimport.Kind) bool { return k == bulkimport.KindSuppliers }
	require.ErrorIs(t, r.retryRow(t, p9Row, nil, onlySuppliers), inbox.ErrNotFound)
	_, err := r.retry.Handle(t.Context(), command.RetryRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: all,
		RowID: inbox.ID(uuid.NewString())})
	require.ErrorIs(t, err, inbox.ErrNotFound)
}

func TestRetryRow_ChildOfAKindTheCallerMayNotImportStaysWaiting(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	noBatches := func(k bulkimport.Kind) bool { return k != bulkimport.KindBatches }
	require.NoError(t, r.retryRow(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`), noBatches))
	require.Equal(t, inbox.StatusResolved, r.row(t, p9Row).Status())
	b1 := r.row(t, b1Row)
	require.Equal(t, inbox.StatusOpen, b1.Status())
	require.Equal(t, bulkimport.CodeWaitingFor, b1.Reasons()[0].Code)
	require.Len(t, r.calls, 1)
}

// A retry lands through a lander per kind: every per-row kind needs one.
func TestNewRetryRowHandler_NeedsALanderForEveryPerRowKind(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() {
		command.NewRetryRowHandler(tenantUoW{tenants: new([]string)}, inboxtest.NewFakeRepository(), importlogtest.NewFakeRepository(),
			map[bulkimport.Kind]command.RowLander{bulkimport.KindSuppliers: fakeLander{}}, time.Now)
	})
}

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
