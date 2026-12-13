package bulkimport_test

import (
	"encoding/json"
	"testing"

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
// landed: the record decides, and the earlier row is named only beside the record that holds the value.
func TestTaken_FirstIsTheEarlierChunksRow(t *testing.T) {
	t.Parallel()
	phone := bulkimport.TakenValue("phone", "+919812345678")
	other := bulkimport.TakenValue("phone", "+919800000000")
	assumed := map[string]string{phone: "C0001"}
	want := &bulkimport.Ref{Kind: bulkimport.KindCustomers, SourceKey: "C0001"}

	dry := bulkimport.NewTaken(true, assumed)
	require.Equal(t, want, dry.First(bulkimport.KindCustomers, phone, false))
	require.Equal(t, want, dry.First(bulkimport.KindCustomers, phone, true))
	require.Nil(t, dry.First(bulkimport.KindCustomers, other, false))

	commit := bulkimport.NewTaken(false, assumed)
	require.Equal(t, want, commit.First(bulkimport.KindCustomers, phone, true))
	require.Nil(t, commit.First(bulkimport.KindCustomers, phone, false), "no record holds it: nothing clashes")
	require.Nil(t, commit.First(bulkimport.KindCustomers, other, true))

	require.Nil(t, bulkimport.Taken{}.First(bulkimport.KindCustomers, phone, true), "a request without assume_taken")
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
