package bulkimport_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

func TestMaxAssumeTaken_IsOnePerRowOfAFullChunk(t *testing.T) {
	t.Parallel()
	require.Equal(t, bulkimport.MaxRows, bulkimport.MaxAssumeTaken)
}

// A taken value names its field and its parts so that no other field or split of the parts gives the
// same string: a bill's party "A|B" with number "C" is not party "A" with number "B|C".
func TestTakenValue_IsOneStringPerFieldAndParts(t *testing.T) {
	t.Parallel()
	seen := map[string][]string{}
	for _, c := range [][]string{
		{"phone", "+919812345678"},
		{"gstin", "+919812345678"},
		{"bill_number", "A|B", "C"},
		{"bill_number", "A", "B|C"},
		{"bill_number", `A","B`},
		{"bill_number", "A", "B"},
		{"bill_number", "AB"},
		{"bill_number", ""},
		{"bill_number"},
	} {
		v := bulkimport.TakenValue(c[0], c[1:]...)
		require.NotContains(t, seen, v, "%v gives the same value as %v", c, seen[v])
		seen[v] = c
	}
	require.Equal(t, `sku:"SKU-1"`, bulkimport.TakenValue("sku", "SKU-1"))
	require.Equal(t, `bill_number:"P1","bill"`, bulkimport.TakenValue("bill_number", "P1", "bill"))
}

// A dry run landed nothing: a value an earlier chunk took clashes, naming that row. A commit reads what
// landed: the record decides, and the earlier row is named only when the record that holds the value is the
// one THIS import landed under the claimed key (owner ruling, lane DR fix round 1). A claim against a record
// another import or a person made, or a claim naming a key that landed something else, names no row: the
// clash is with the record alone.
func TestTaken_FirstIsTheEarlierChunksRow(t *testing.T) {
	t.Parallel()
	phone := bulkimport.TakenValue("phone", "+919812345678")
	other := bulkimport.TakenValue("phone", "+919800000000")
	assumed := map[string]string{phone: "C0001", other: "C0002"}
	want := &bulkimport.Ref{Kind: bulkimport.KindCustomers, SourceKey: "C0001"}
	imp, earlier := uuid.New(), uuid.New()

	dry := bulkimport.NewTaken(true, assumed)
	require.Equal(t, want, dry.First(bulkimport.KindCustomers, phone, ""))
	require.Equal(t, want, dry.First(bulkimport.KindCustomers, phone, "lead-9"))
	require.Nil(t, dry.First(bulkimport.KindCustomers, bulkimport.TakenValue("phone", "+919811111111"), ""))
	dryAsked := false
	got, err := dry.Confirm(t.Context(), imp, func(context.Context, []string) (map[string]bulkimport.Known, error) {
		dryAsked = true
		return map[string]bulkimport.Known{}, nil
	})
	require.NoError(t, err)
	require.False(t, dryAsked, "a dry run looks nothing up")
	require.Equal(t, want, got.First(bulkimport.KindCustomers, phone, ""))

	commit := bulkimport.NewTaken(false, assumed)
	require.Nil(t, commit.First(bulkimport.KindCustomers, phone, "lead-1"), "an unconfirmed claim names no row")
	var asked []string
	commit, err = commit.Confirm(t.Context(), imp, func(_ context.Context, keys []string) (map[string]bulkimport.Known, error) {
		asked = keys
		return map[string]bulkimport.Known{
			"C0001": {RecordID: "lead-1", ImportID: imp},
			"C0002": {RecordID: "lead-2", ImportID: earlier}, // another import landed C0002
		}, nil
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"C0001", "C0002"}, asked)
	require.Equal(t, want, commit.First(bulkimport.KindCustomers, phone, "lead-1"), "this import's row holds it")
	require.Nil(t, commit.First(bulkimport.KindCustomers, phone, ""), "no record holds it: nothing clashes")
	require.Nil(t, commit.First(bulkimport.KindCustomers, phone, "lead-7"), "a record the claimed row did not land holds it")
	require.Nil(t, commit.First(bulkimport.KindCustomers, other, "lead-2"), "another import's record")

	_, err = bulkimport.NewTaken(false, assumed).Confirm(t.Context(), imp, func(context.Context, []string) (map[string]bulkimport.Known, error) {
		return nil, errors.New("down")
	})
	require.Error(t, err)

	none, err := bulkimport.Taken{}.Confirm(t.Context(), imp, func(context.Context, []string) (map[string]bulkimport.Known, error) {
		t.Fatal("a request without assume_taken looks nothing up")
		return map[string]bulkimport.Known{}, nil
	})
	require.NoError(t, err)
	require.Nil(t, none.First(bulkimport.KindCustomers, phone, "lead-1"), "a request without assume_taken")
}

// assume_taken and takes are optional on the wire: a request or answer without them is the same as before.
func TestAssumeTaken_WireMembers(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(bulkimport.LandingRequest[map[string]string]{FileName: "f.xlsx", Rows: []map[string]string{{}}})
	require.NoError(t, err)
	require.NotContains(t, string(b), "assume_taken")
	b, err = json.Marshal(bulkimport.LandingRequest[map[string]string]{FileName: "f.xlsx", AssumeTaken: map[string]string{"v": "K1"}})
	require.NoError(t, err)
	require.Contains(t, string(b), `"assume_taken":{"v":"K1"}`)

	b, err = json.Marshal(bulkimport.Landed{SourceKey: "K1", State: bulkimport.StateCreated})
	require.NoError(t, err)
	require.NotContains(t, string(b), "takes")
	b, err = json.Marshal(bulkimport.Landed{SourceKey: "K1", State: bulkimport.StateCreated, Takes: []string{"v"}})
	require.NoError(t, err)
	require.Contains(t, string(b), `"takes":["v"]`)
}

// The longest value a row can take fits MaxTakenValueBytes: four parts (a bill's party key, kind, number and
// date) of at most MaxSourceKeyRunes runes each, every rune quoted at its longest (\U escape).
func TestMaxTakenValueBytes_HoldsTheLongestValue(t *testing.T) {
	t.Parallel()
	part := strings.Repeat("\U000E0001", bulkimport.MaxSourceKeyRunes) // not printable: quoted as \U000e0001
	v := bulkimport.TakenValue("opening_difference", part, part, part, part)
	require.LessOrEqual(t, len(v), bulkimport.MaxTakenValueBytes)
}
