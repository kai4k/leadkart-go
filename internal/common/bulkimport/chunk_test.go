package bulkimport_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

type row struct {
	Key string `json:"source_key"`
}

var errTaken = errors.New("key taken")

type chunkRig struct {
	steps  bulkimport.ChunkSteps[row]
	landed int
	dry    int
	txs    int
	held   map[uuid.UUID]bulkimport.HeldRowView
}

func newChunkRig() *chunkRig {
	r := &chunkRig{held: map[uuid.UUID]bulkimport.HeldRowView{}}
	r.steps = bulkimport.ChunkSteps[row]{
		Kind: bulkimport.KindCustomers,
		InTenantTx: func(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
			r.txs++
			return fn(ctx)
		},
		Read: func(_ context.Context, _ string, id uuid.UUID) (bulkimport.HeldRowView, error) {
			if v, ok := r.held[id]; ok {
				return v, nil
			}
			return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
		},
		Dry: func(_ context.Context, req bulkimport.LandingRequest[row]) ([]bulkimport.Landed, error) {
			r.dry++
			out := make([]bulkimport.Landed, len(req.Rows))
			for i := range out {
				out[i] = bulkimport.Landed{State: bulkimport.StateCreated, ID: uuid.NewString()}
			}
			return out, nil
		},
		Land: func(_ context.Context, req bulkimport.LandingRequest[row], _ *bulkimport.RetryOf) ([]bulkimport.Landed, error) {
			r.landed += len(req.Rows)
			if len(req.Rows) > 0 && req.Rows[0].Key == "taken" {
				return nil, errTaken
			}
			return make([]bulkimport.Landed, len(req.Rows)), nil
		},
		Conflict: func(err error) bool { return errors.Is(err, errTaken) },
	}
	return r
}

func memberIn(req bulkimport.LandingRequest[row], cmd uuid.UUID) bulkimport.ChunkIn[row] {
	return bulkimport.ChunkIn[row]{TenantID: "t", Actor: bulkimport.Actor{MembershipID: uuid.New()}, Request: req, CommandID: cmd}
}

// A dry run reads only (and answers no id); a commit lands in one transaction and needs its command id; a
// racing commit's key error is the contract's conflict.
func TestRunChunk_DryRunCommitAndConflict(t *testing.T) {
	t.Parallel()
	r := newChunkRig()
	imp := uuid.New()

	res, err := bulkimport.RunChunk(t.Context(), r.steps, memberIn(bulkimport.LandingRequest[row]{DryRun: true, FileName: "f", Rows: []row{{"a"}}}, uuid.Nil))
	require.NoError(t, err)
	require.Equal(t, 1, r.dry)
	require.Zero(t, r.txs+r.landed, "a dry run writes nothing")
	require.Empty(t, res.Rows[0].ID)

	_, err = bulkimport.RunChunk(t.Context(), r.steps, memberIn(bulkimport.LandingRequest[row]{ImportID: imp, FileName: "f", Rows: []row{{"a"}}}, uuid.Nil))
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)

	_, err = bulkimport.RunChunk(t.Context(), r.steps, memberIn(bulkimport.LandingRequest[row]{ImportID: imp, FileName: "f", Rows: []row{{"a"}, {"b"}}}, uuid.New()))
	require.NoError(t, err)
	require.Equal(t, 1, r.txs)
	require.Equal(t, 2, r.landed)

	_, err = bulkimport.RunChunk(t.Context(), r.steps, memberIn(bulkimport.LandingRequest[row]{ImportID: imp, FileName: "f", Rows: []row{{"taken"}}}, uuid.New()))
	require.ErrorIs(t, err, bulkimport.ErrConflict)
}

// A retry reads its rows through the inbox and lands them under the held row's import; a stale row of a
// released retry is skipped and told, a missing row of a strict one refuses.
func TestRunChunk_RetryStrictAndReleased(t *testing.T) {
	t.Parallel()
	r := newChunkRig()
	imp := uuid.New()
	good, stale := uuid.New(), uuid.New()
	r.held[good] = bulkimport.HeldRowView{RowID: good, ImportID: imp, Kind: bulkimport.KindCustomers, Payload: []byte(`{"source_key":"a"}`), Version: 2, Open: true}
	r.held[stale] = bulkimport.HeldRowView{RowID: stale, ImportID: imp, Kind: bulkimport.KindCustomers, Payload: []byte(`{"source_key":"b"}`), Version: 3, Open: true}
	in := bulkimport.ChunkIn[row]{TenantID: "t", Actor: bulkimport.Actor{MembershipID: uuid.New()},
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: good, Version: 2}}}}

	res, err := bulkimport.RunChunk(t.Context(), r.steps, in)
	require.NoError(t, err)
	require.Equal(t, imp, res.ImportID, "landed under the held row's import")
	require.Equal(t, 1, r.landed)

	missing := in
	missing.Retry = &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: uuid.New(), Version: 2}}}
	_, err = bulkimport.RunChunk(t.Context(), r.steps, missing)
	require.ErrorIs(t, err, bulkimport.ErrHeldRowNotFound)

	rel := in
	rel.Released = true
	rel.Retry = &bulkimport.RetryOf{CascadeKinds: []bulkimport.Kind{bulkimport.KindCustomers},
		Rows: []bulkimport.RowRef{{RowID: stale, Version: 2}, {RowID: good, Version: 2}}}
	res, err = bulkimport.RunChunk(t.Context(), r.steps, rel)
	require.NoError(t, err)
	require.Len(t, res.Skipped, 1, "the stale row is reported once, on the result")
	require.Equal(t, bulkimport.RowRef{RowID: stale, Version: 2}, res.Skipped[0].Ref)
	require.Equal(t, 2, r.landed, "the open row landed again, the stale one did not")
}

func TestStorableKeysAndChoiceKey(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"C1"}, bulkimport.StorableKeys([]string{"", "C1", "a\x00b"}))
	require.Equal(t, "thirdparty", bulkimport.ChoiceKey("Third-Party"))
}

// Events of one batch merge into the first's place, in order; others stay, and later events append in place.
func TestBatchEvents_MergesIntoTheFirstOfABatch(t *testing.T) {
	t.Parallel()
	type ev struct {
		batch string
		items []int
	}
	key := func(e ev) (string, bool) { return e.batch, e.batch != "" }
	merge := func(first, later ev) ev { first.items = append(first.items, later.items...); return first }
	got := bulkimport.BatchEvents([]ev{{"a", []int{1}}, {"", []int{9}}, {"a", []int{2}}, {"b", []int{3}}, {"a", []int{4}}}, key, merge)
	require.Equal(t, []ev{{"a", []int{1, 2, 4}}, {"", []int{9}}, {"b", []int{3}}}, got)
}
