package bulkimport_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// retryRow is a kind's row as a held payload decodes into it: embedded parts (one by pointer), a typed member.
type retryRow struct {
	retryKey
	*RetryNote
	Name  string `json:"name"`
	Count int    `json:"count,omitempty"`
	Skip  string `json:"-"`
}

// RetryNote is embedded by pointer: its members are the row's too.
type RetryNote struct {
	Note string `json:"note"`
}

type retryKey struct {
	Key string `json:"source_key"`
}

// inbox is the imports query a retry reads held rows through, as a func over a map.
func inbox(rows ...bulkimport.HeldRowView) bulkimport.HeldRowRead {
	byID := map[uuid.UUID]bulkimport.HeldRowView{}
	for _, r := range rows {
		byID[r.RowID] = r
	}
	return func(_ context.Context, id uuid.UUID) (bulkimport.HeldRowView, error) {
		v, ok := byID[id]
		if !ok {
			return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
		}
		return v, nil
	}
}

func openRow(importID uuid.UUID, version int64, payload string) bulkimport.HeldRowView {
	return bulkimport.HeldRowView{RowID: uuid.New(), ImportID: importID, Kind: bulkimport.KindSuppliers,
		SourceKey: "S1", Payload: json.RawMessage(payload), Version: version, Open: true}
}

func refOf(v bulkimport.HeldRowView) bulkimport.RowRef {
	return bulkimport.RowRef{RowID: v.RowID, Version: v.Version}
}

func TestReadHeldRows_DecodesEveryOpenRowAtItsVersion(t *testing.T) {
	t.Parallel()
	imp := uuid.New()
	a, b := openRow(imp, 2, `{"source_key":"S1","name":"Alpha"}`), openRow(imp, 0, `{"source_key":"S2","name":"Beta","count":3}`)
	got, err := bulkimport.ReadHeldRows[retryRow](t.Context(), inbox(a, b), bulkimport.KindSuppliers, []bulkimport.RowRef{refOf(a), refOf(b)})
	require.NoError(t, err)
	require.Equal(t, imp, got.ImportID)
	require.Equal(t, []retryRow{{retryKey: retryKey{"S1"}, Name: "Alpha"}, {retryKey: retryKey{"S2"}, Name: "Beta", Count: 3}}, got.Rows)
	require.Equal(t, []bulkimport.RowRef{refOf(a), refOf(b)}, got.Refs)
	require.Empty(t, got.Skipped)
}

// A retry by hand is all or nothing: the first row that is not the caller's to land refuses the retry.
func TestReadHeldRows_RefusesARowNotOpenAtTheVersionRead(t *testing.T) {
	t.Parallel()
	imp := uuid.New()
	good := openRow(imp, 1, `{"source_key":"S1","name":"Alpha"}`)
	closed := openRow(imp, 1, `{"source_key":"S2","name":"Beta"}`)
	closed.Open = false
	product := openRow(imp, 1, `{"source_key":"S3","name":"Gamma"}`)
	product.Kind = bulkimport.KindProducts
	other := openRow(uuid.New(), 1, `{"source_key":"S4","name":"Delta"}`)
	bad := openRow(imp, 1, `{"source_key":"S5","name":7}`)
	read := inbox(good, closed, product, other, bad)
	for name, tc := range map[string]struct {
		refs []bulkimport.RowRef
		want error
	}{
		"no rows":            {nil, bulkimport.ErrHeldRowNotFound},
		"missing":            {[]bulkimport.RowRef{{RowID: uuid.New()}}, bulkimport.ErrHeldRowNotFound},
		"another kind's":     {[]bulkimport.RowRef{refOf(good), refOf(product)}, bulkimport.ErrHeldRowNotFound},
		"of another import":  {[]bulkimport.RowRef{refOf(good), refOf(other)}, bulkimport.ErrHeldRowNotFound},
		"closed":             {[]bulkimport.RowRef{refOf(closed)}, bulkimport.ErrHeldRowClosed},
		"at another version": {[]bulkimport.RowRef{{RowID: good.RowID, Version: 2}}, bulkimport.ErrHeldRowMoved},
		"not the kind's row": {[]bulkimport.RowRef{refOf(bad)}, bulkimport.ErrHeldPayloadInvalid},
	} {
		_, err := bulkimport.ReadHeldRows[retryRow](t.Context(), read, bulkimport.KindSuppliers, tc.refs)
		require.ErrorIs(t, err, tc.want, name)
	}
}

func TestReadHeldRows_AFailedReadIsNoRefusal(t *testing.T) {
	t.Parallel()
	down := errors.New("pool closed")
	read := func(context.Context, uuid.UUID) (bulkimport.HeldRowView, error) {
		return bulkimport.HeldRowView{}, down
	}
	refs := []bulkimport.RowRef{{RowID: uuid.New()}}
	_, err := bulkimport.ReadHeldRows[retryRow](t.Context(), read, bulkimport.KindSuppliers, refs)
	require.ErrorIs(t, err, down)
	_, err = bulkimport.ReadReleasedRows[retryRow](t.Context(), read, bulkimport.KindSuppliers, suppliersCascade, refs)
	require.ErrorIs(t, err, down, "a release retries a failed read too")
}

func TestReadHeldRows_RefusesMoreThanAChunk(t *testing.T) {
	t.Parallel()
	refs := make([]bulkimport.RowRef, bulkimport.MaxRows+1)
	_, err := bulkimport.ReadHeldRows[retryRow](t.Context(), inbox(), bulkimport.KindSuppliers, refs)
	require.Error(t, err)
	_, err = bulkimport.ReadReleasedRows[retryRow](t.Context(), inbox(), bulkimport.KindSuppliers, suppliersCascade, refs)
	require.Error(t, err)
}

// A release (the cascade, review-lane-P I-3) lands what is still open at the version released and reports
// the rest: a row a person closed, edited or left undecodable never blocks the others waiting on the key.
func TestReadReleasedRows_AStaleRowDoesNotBlockTheRest(t *testing.T) {
	t.Parallel()
	imp := uuid.New()
	moved := openRow(imp, 3, `{"source_key":"S1","name":"Alpha"}`)
	lands := openRow(imp, 1, `{"source_key":"S2","name":"Beta"}`)
	closed := openRow(imp, 1, `{"source_key":"S3","name":"Gamma"}`)
	closed.Open = false
	bad := openRow(imp, 1, `not json`)
	refs := []bulkimport.RowRef{{RowID: moved.RowID, Version: 2}, refOf(lands), refOf(closed), refOf(bad)}

	got, err := bulkimport.ReadReleasedRows[retryRow](t.Context(), inbox(moved, lands, closed, bad), bulkimport.KindSuppliers, suppliersCascade, refs)
	require.NoError(t, err)
	require.Equal(t, imp, got.ImportID)
	require.Equal(t, []retryRow{{retryKey: retryKey{"S2"}, Name: "Beta"}}, got.Rows)
	require.Equal(t, []bulkimport.RowRef{refOf(lands)}, got.Refs)
	want := []error{bulkimport.ErrHeldRowMoved, bulkimport.ErrHeldRowClosed, bulkimport.ErrHeldPayloadInvalid}
	require.Len(t, got.Skipped, len(want))
	for i, w := range want {
		require.ErrorIs(t, got.Skipped[i].Reason, w, "skipped %d", i)
	}
	require.Equal(t, refOf(closed), got.Skipped[1].Ref)
}

// Inbox rows are never deleted and imports groups a release by its kind and import, so a released row the
// read answers missing, of another kind or of another import is a misbinding or an imports bug, never a
// person's doing: the release fails closed (redelivered, then dead-lettered), never skipped, and the error
// is no not-found a subscriber could take for a stale row.
func TestReadReleasedRows_ARowNotTheReleasesFailsClosed(t *testing.T) {
	t.Parallel()
	imp := uuid.New()
	lands := openRow(imp, 1, `{"source_key":"S1","name":"Alpha"}`)
	product := openRow(imp, 1, `{"source_key":"S2","name":"Beta"}`)
	product.Kind = bulkimport.KindProducts
	other := openRow(uuid.New(), 1, `{"source_key":"S3","name":"Gamma"}`)
	read := inbox(lands, product, other)
	for name, ref := range map[string]bulkimport.RowRef{
		"missing":           {RowID: uuid.New(), Version: 1},
		"another kind's":    refOf(product),
		"of another import": refOf(other),
	} {
		_, err := bulkimport.ReadReleasedRows[retryRow](t.Context(), read, bulkimport.KindSuppliers, suppliersCascade, []bulkimport.RowRef{refOf(lands), ref})
		require.ErrorIs(t, err, bulkimport.ErrReleasedRowAbsent, name)
		require.NotErrorIs(t, err, bulkimport.ErrHeldRowNotFound, name)
	}
}

func TestReadReleasedRows_EveryRowStaleLandsNothing(t *testing.T) {
	t.Parallel()
	closed := openRow(uuid.New(), 1, `{"source_key":"S1","name":"Alpha"}`)
	closed.Open = false
	got, err := bulkimport.ReadReleasedRows[retryRow](t.Context(), inbox(closed), bulkimport.KindSuppliers, suppliersCascade, []bulkimport.RowRef{refOf(closed)})
	require.NoError(t, err)
	require.Empty(t, got.Rows)
	require.Empty(t, got.Refs)
	require.Equal(t, uuid.Nil, got.ImportID)
	require.Len(t, got.Skipped, 1)
}

func TestDecodeHeldRow_NamesTheMemberAtFault(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		payload string
		field   string
		code    string
	}{
		"an unknown member, the first by name":   {`{"source_key":"S1","zeta":"x","alpha":"y"}`, "alpha", bulkimport.CodeUnknownField},
		"an unknown member holding U+0000":       {`{"source_key":"S1","a\u0000b":"y"}`, "ab", bulkimport.CodeUnknownField},
		"a member named only by U+0000":          {`{"source_key":"S1","\u0000":"y"}`, bulkimport.FieldPayload, bulkimport.CodeUnknownField},
		"a member of the json:\"-\" field":       {`{"source_key":"S1","Skip":"y"}`, "Skip", bulkimport.CodeUnknownField},
		"a member of the wrong type":             {`{"source_key":"S1","count":"three"}`, "count", bulkimport.CodeInvalid},
		"no object":                              {`"S1"`, bulkimport.FieldPayload, bulkimport.CodeInvalid},
		"null":                                   {`null`, bulkimport.FieldPayload, bulkimport.CodeInvalid},
		"a member named in another case":         {`{"source_key":"S1","Name":"x"}`, "Name", bulkimport.CodeUnknownField},
		"a member of an embedded pointer, typed": {`{"source_key":"S1","note":7}`, "note", bulkimport.CodeInvalid},
		"not json":                               {`{`, bulkimport.FieldPayload, bulkimport.CodeInvalid},
		"data after the object":                  {`{"source_key":"S1"} {}`, bulkimport.FieldPayload, bulkimport.CodeInvalid},
	} {
		_, err := bulkimport.DecodeHeldRow[retryRow](json.RawMessage(tc.payload))
		var pe *bulkimport.HeldPayloadError
		require.ErrorAs(t, err, &pe, name)
		require.ErrorIs(t, err, bulkimport.ErrHeldPayloadInvalid, name)
		require.Equal(t, bulkimport.HeldPayloadError{Field: tc.field, Code: tc.code}, *pe, name)
	}
	row, err := bulkimport.DecodeHeldRow[retryRow](json.RawMessage(`{"source_key":"S1","name":"Alpha","count":2,"note":"n"}`))
	require.NoError(t, err)
	require.Equal(t, retryRow{retryKey: retryKey{"S1"}, RetryNote: &RetryNote{Note: "n"}, Name: "Alpha", Count: 2}, row)
}

func TestRetriedRows_StateEachRowAtTheVersionRead(t *testing.T) {
	t.Parallel()
	a, b := bulkimport.RowRef{RowID: uuid.New(), Version: 4}, bulkimport.RowRef{RowID: uuid.New(), Version: 0}
	wait := bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Field: "supplier", Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S9"}}
	got := bulkimport.RetriedRows([]bulkimport.RowRef{a, b}, []bulkimport.Landed{
		{State: bulkimport.StateCreated, ID: "r1"},
		{State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{wait}},
	})
	require.Equal(t, []bulkimport.RetriedRow{
		{RowID: a.RowID, Version: 4, State: bulkimport.StateCreated},
		{RowID: b.RowID, Version: 0, State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{wait}, WaitingFor: wait.Ref},
	}, got)
}

// A redelivered release is the same chunk to the import log; another kind or import of it is another.
func TestReleasedChunkID_IsTheReleasesOwn(t *testing.T) {
	t.Parallel()
	release, imp := uuid.New(), uuid.New()
	id := bulkimport.ReleasedChunkID(release, bulkimport.KindBatches, imp)
	require.Equal(t, uuid.NewSHA1(release, []byte("batches"+imp.String())), id, "the lanes' derivation, kept")
	require.Equal(t, id, bulkimport.ReleasedChunkID(release, bulkimport.KindBatches, imp))
	require.NotEqual(t, id, bulkimport.ReleasedChunkID(release, bulkimport.KindProducts, imp))
	require.NotEqual(t, id, bulkimport.ReleasedChunkID(release, bulkimport.KindBatches, uuid.New()))
	require.NotEqual(t, id, bulkimport.ReleasedChunkID(uuid.New(), bulkimport.KindBatches, imp))
}

func TestParseKinds_KeepsTheKnownInOrder(t *testing.T) {
	t.Parallel()
	require.Equal(t, []bulkimport.Kind{bulkimport.KindBatches, bulkimport.KindSuppliers},
		bulkimport.ParseKinds([]string{"batches", "opening_bills", "", "suppliers"}))
	require.Empty(t, bulkimport.ParseKinds(nil))
}

// suppliersCascade is a release's snapshot of the kinds its retrying person could import, suppliers among them.
var suppliersCascade = []bulkimport.Kind{bulkimport.KindSuppliers, bulkimport.KindOpeningPayables}

// A release lands only a kind inside its own cascade snapshot (review M-5): a release of any other kind is an
// imports bug widening authority, refused before a row is read, and never worth a redelivery.
func TestReadReleasedRows_RefusesAKindOutsideItsCascade(t *testing.T) {
	t.Parallel()
	row := openRow(uuid.New(), 1, `{"source_key":"S1","name":"Alpha"}`)
	reads := 0
	read := func(ctx context.Context, id uuid.UUID) (bulkimport.HeldRowView, error) {
		reads++
		return inbox(row)(ctx, id)
	}
	for name, cascade := range map[string][]bulkimport.Kind{
		"no cascade":        nil,
		"other kinds only":  {bulkimport.KindProducts, bulkimport.KindBatches},
		"the parent's only": {bulkimport.KindCustomers},
	} {
		got, err := bulkimport.ReadReleasedRows[retryRow](t.Context(), read, bulkimport.KindSuppliers, cascade, []bulkimport.RowRef{refOf(row)})
		require.ErrorIs(t, err, bulkimport.ErrReleaseOutsideCascade, name)
		require.NotErrorIs(t, err, bulkimport.ErrReleasedRowAbsent, name)
		require.Empty(t, got.Rows, name)
	}
	require.Zero(t, reads, "a refused release reads no row")

	got, err := bulkimport.ReadReleasedRows[retryRow](t.Context(), read, bulkimport.KindSuppliers, suppliersCascade, []bulkimport.RowRef{refOf(row)})
	require.NoError(t, err)
	require.Len(t, got.Rows, 1)
}
