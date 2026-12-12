package relaxations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const sample = `package x

func TestArch_One(t *testing.T) {
	// arch-relaxation: TestArch_One | a map, with a | pipe
	// and a second line.
	allow := map[string]bool{
		"a": true,
		"b": true,
	}
	_ = allow
}

// arch-relaxation: TestArch_Two | a slice and a struct key
var seams = map[key]bool{
	{"f.go", "T"}: true,
}

// arch-relaxation: TestArch_Three | an empty list
var none = []string{}
`

func TestCollect_ReadsMapsSlicesAndStructKeys(t *testing.T) {
	t.Parallel()
	rows, err := CollectSource("x_test.go", []byte(sample))
	require.NoError(t, err)
	require.Equal(t, []Row{
		{Test: "TestArch_One", Entries: []string{"a", "b"}, Rationale: "a map, with a | pipe and a second line."},
		{Test: "TestArch_Two", Entries: []string{"f.go T"}, Rationale: "a slice and a struct key"},
		{Test: "TestArch_Three", Entries: nil, Rationale: "an empty list"},
	}, rows)
}

func TestCollect_RefusesACommentWithNoLiteral(t *testing.T) {
	t.Parallel()
	_, err := CollectSource("x_test.go", []byte("package x\n\n// arch-relaxation: T | r\nvar n = 1\n"))
	require.Error(t, err)
}

func TestRender_EscapesPipesAndNamesEmptyLists(t *testing.T) {
	t.Parallel()
	got := Render([]Row{{Test: "T", Entries: []string{"a|b"}, Rationale: "x|y"}, {Test: "U", Rationale: "none"}})
	require.Contains(t, got, "| `T` | `a\\|b` | x\\|y |")
	require.Contains(t, got, "| `U` | (none) | none |")
}

func TestSplice_ReplacesOnlyBetweenTheMarkers(t *testing.T) {
	t.Parallel()
	doc := "head\n" + Begin + "\nold\n" + End + "\ntail\n"
	got, err := Splice(doc, "NEW\n")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(got, "head\n"+Begin+"\n\nNEW\n\n"+End+"\ntail\n"))
	again, err := Splice(got, "NEW\n")
	require.NoError(t, err)
	require.Equal(t, got, again, "splicing twice is stable")
	_, err = Splice("no markers", "x")
	require.Error(t, err)
}
