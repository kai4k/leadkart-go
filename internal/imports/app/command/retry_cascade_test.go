package command_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// The retry's settle, cascade, chunking and child races over the fakes (review of Task 11, fix round
// 1: I1, I3, M1, M2, M3).

func (r *inboxRig) retryOutcome(t *testing.T, id inbox.ID, p *json.RawMessage) (command.RetryOutcome, error) {
	t.Helper()
	return r.retry.Handle(t.Context(), command.RetryRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: all,
		RowID: id, Version: int64(r.row(t, id).Version()), Payload: p})
}

func waits(kind, key string) (*inbox.Ref, []inbox.Reason) {
	ref := &inbox.Ref{Kind: kind, SourceKey: key}
	return ref, []inbox.Reason{{Code: bulkimport.CodeWaitingFor, Field: "parent_key", Ref: ref}}
}

func rowID(n int) inbox.ID { return inbox.ID(fmt.Sprintf("0190d000-0000-7000-8000-%012x", 0x100000+n)) }

// I1 (pre-flight H7's re-read): a row held without a key (its key held U+0000, which the hold strips
// from the payload) lands under its payload's key; that key's claim never names the keyless row, so
// the retry resolves it. A second retry is refused: the log is never moved twice.
func TestRetryRow_AKeylessRowResolvesWhenItsPayloadKeyLands(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	keyless := rowID(1)
	r.hold(t, keyless, "products", "", `{"name":"NO KEY","source_key":"K"}`, []inbox.Reason{{Code: "invalid_characters", Field: "source_key"}}, nil)

	_, err := r.retryOutcome(t, keyless, nil)
	require.NoError(t, err)
	got := r.row(t, keyless)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.Equal(t, inbox.LandedIncomplete, got.ResolvedState())
	require.Equal(t, p9Rec, got.RecordID())

	_, err = r.retryOutcome(t, keyless, nil)
	require.ErrorIs(t, err, inbox.ErrClosed)
	require.Len(t, r.calls, 1, "one landing, one retry chunk")
}

// I1 on the children's path: a keyless child waiting for the fixed parent resolves when it lands.
func TestRetryRow_AKeylessChildResolvesWhenItLands(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	child := rowID(2)
	parent, reasons := waits("products", "P9")
	r.hold(t, child, "batches", "", `{"batch_number":"NB9","product_key":"P9","source_key":"B9"}`, reasons, parent)

	_, err := r.retryOutcome(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`))
	require.NoError(t, err)
	got := r.row(t, child)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.Equal(t, inbox.LandedCreated, got.ResolvedState())
}

// M1: fixing the root lands the whole chain in the same retry: the supplier, the product waiting for
// it, the batch waiting for the product.
func TestRetryRow_AFixedRootUnlocksTheWholeChain(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	r.decides[bulkimport.KindSuppliers] = func(p json.RawMessage) bulkimport.Landed {
		return bulkimport.Landed{SourceKey: keyOf(p), State: bulkimport.StateCreated, ID: uuid.NewString()}
	}
	supplier, product, batch := rowID(3), rowID(4), rowID(5)
	r.hold(t, supplier, "suppliers", "S1", `{"name":"Medisun","source_key":"S1"}`, []inbox.Reason{{Code: "required", Field: "state"}}, nil)
	sRef, sReasons := waits("suppliers", "S1")
	r.hold(t, product, "products", "P7", `{"manufacturer_key":"S1","name":"NEMOCIN 250","source_key":"P7"}`, sReasons, sRef)
	pRef, pReasons := waits("products", "P7")
	r.hold(t, batch, "batches", "B7", `{"batch_number":"NB7","product_key":"P7","source_key":"B7"}`, pReasons, pRef)

	out, err := r.retryOutcome(t, supplier, nil)
	require.NoError(t, err)
	require.Empty(t, out.LeftOpen)
	for _, id := range []inbox.ID{supplier, product, batch} {
		require.Equal(t, inbox.StatusResolved, r.row(t, id).Status(), id)
	}
	kinds := make([]bulkimport.Kind, 0, len(r.calls))
	for _, c := range r.calls {
		kinds = append(kinds, c.Kind)
	}
	require.Equal(t, []bulkimport.Kind{bulkimport.KindSuppliers, bulkimport.KindProducts, bulkimport.KindBatches}, kinds)
}

// I3: a parent's children land at most bulkimport.MaxRows to a landing (the chunk contract), each
// landing one retry chunk.
func TestRetryRow_ChildrenLandInChunksOfMaxRows(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	parent, reasons := waits("products", "P9")
	for i := range bulkimport.MaxRows + 1 {
		key := fmt.Sprintf("BX%d", i)
		r.hold(t, rowID(100+i), "batches", key, `{"batch_number":"N`+key+`","product_key":"P9","source_key":"`+key+`"}`, reasons, parent)
	}
	_, err := r.retryOutcome(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`))
	require.NoError(t, err)
	var sizes []int
	for _, c := range r.calls[1:] {
		sizes = append(sizes, len(c.Payloads))
	}
	require.ElementsMatch(t, []int{bulkimport.MaxRows, 2}, sizes, "B1 and the 501 batches: 502 children in two landings")
	for i := range bulkimport.MaxRows + 1 {
		require.Equal(t, inbox.StatusResolved, r.row(t, rowID(100+i)).Status())
	}
}

// raceOn answers bulkimport.ErrConflict for kind's landings, as a kind's handler does when another
// transaction took a key or a record meanwhile.
type raceOn struct {
	command.RowLander
	kind bulkimport.Kind
}

func (l raceOn) Land(ctx context.Context, in command.LandRows) ([]bulkimport.Landed, error) {
	if in.Kind == l.kind {
		return nil, fmt.Errorf("land: %w", bulkimport.ErrConflict)
	}
	return l.RowLander.Land(ctx, in)
}

// M2: a race on a child's landing leaves that chunk's rows open, says so, and the parent's fix
// commits (each child chunk runs under its own savepoint).
func TestRetryRow_AChildRaceLeavesItsChunkOpenAndTheParentCommits(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	r.raceOn(t, bulkimport.KindBatches)
	out, err := r.retryOutcome(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`))
	require.NoError(t, err)
	require.Equal(t, []inbox.ID{b1Row}, out.LeftOpen)
	require.Equal(t, inbox.StatusResolved, r.row(t, p9Row).Status())
	require.Equal(t, inbox.StatusOpen, r.row(t, b1Row).Status())
	require.Equal(t, []string{"savepoint"}, *r.savepoints)
}

// A race on the row itself rolls the whole retry back: 409, nothing kept.
func TestRetryRow_ARaceOnTheRowItselfFailsTheRetry(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	r.raceOn(t, bulkimport.KindProducts)
	_, err := r.retryOutcome(t, p9Row, nil)
	require.ErrorIs(t, err, bulkimport.ErrConflict)
}

// M3: an edit that makes the row the same as another open row names that row.
func TestRetryRow_AnEditRepeatingAnOpenRowNamesTheTwin(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	twin := rowID(6)
	r.hold(t, twin, "products", "P9", `{"name":"NEMOCIN 500 INJ","sku":"NEM500-B","source_key":"P9"}`, []inbox.Reason{{Code: "invalid", Field: "mrp"}}, nil)
	_, err := r.retryOutcome(t, p9Row, payload(`{"source_key":"P9","name":"NEMOCIN 500 INJ","sku":"NEM500-B"}`))
	require.ErrorIs(t, err, inbox.ErrOpenTwin)
	te, ok := errors.AsType[*inbox.OpenTwinError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, twin, te.TwinID)
}

// I3 for a dismissal: every open child, past one chunk, is told its parent was dismissed.
func TestDismissRow_TellsEveryChildPastOneChunk(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	parent, reasons := waits("products", "P9")
	for i := range bulkimport.MaxRows + 1 {
		key := fmt.Sprintf("BD%d", i)
		r.hold(t, rowID(1000+i), "batches", key, `{"product_key":"P9","source_key":"`+key+`"}`, reasons, parent)
	}
	require.NoError(t, r.dismissRow(t, p9Row, "not ours", all))
	for i := range bulkimport.MaxRows + 1 {
		require.Equal(t, inbox.CodeParentDismissed, r.row(t, rowID(1000+i)).Reasons()[0].Code)
	}
}
