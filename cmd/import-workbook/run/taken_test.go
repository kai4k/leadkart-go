package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// uniqueLander answers like the bulk routes' rule 4 on one member (field): a landed row takes its value
// (takes), and a value an earlier row of the chunk or assume_taken names is to fix clashes_with that row.
// Every call is recorded.
type uniqueLander struct {
	field string
	calls []landing
}

func (u *uniqueLander) Land(_ context.Context, kind string, req client.Request) (client.Answer, error) {
	u.calls = append(u.calls, landing{kind: kind, req: req})
	ans := client.Answer{ImportID: "import-" + kind}
	first := map[string]string{}
	for i, r := range req.Rows {
		l := client.Landed{Index: i, SourceKey: r["source_key"], State: bulkimport.StateCreated}
		if v := r[u.field]; v != "" {
			value := bulkimport.TakenValue(u.field, v)
			by, earlier := req.AssumeTaken[value]
			if !earlier {
				by, earlier = first[value]
			}
			if earlier {
				l.State = bulkimport.StateToFix
				l.Reasons = []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: u.field, Ref: &bulkimport.Ref{Kind: bulkimport.Kind(kind), SourceKey: by}}}
			} else {
				first[value] = l.SourceKey
				l.Takes = []string{value}
			}
		}
		ans.Results = append(ans.Results, l)
	}
	return ans, nil
}

func (u *uniqueLander) of(kind string, dry bool) []client.Request {
	var out []client.Request
	for _, c := range u.calls {
		if c.kind == kind && c.req.DryRun == dry {
			out = append(out, c.req)
		}
	}
	return out
}

// customersSharingAPhone is a Customers sheet of n rows, each with its own phone but row 1 and row at (1-based,
// among the rows), which share one.
func customersSharingAPhone(n, at int) []map[string]string {
	return keyed(n, "C", func(i int, m map[string]string) {
		m["phone"] = fmt.Sprintf("98%08d", i)
		if i == at-1 {
			m["phone"] = "9800000000"
		}
	})
}

// A phone the first chunk took and the second repeats: the second chunk's dry run is sent again with the
// value and the row that took it (assume_taken), so its answer is the commit's; the commit sends what the
// earlier commits took. A chunk whose values no earlier chunk took is sent once.
func TestImport_AValueAnEarlierChunkTookIsSentBack(t *testing.T) {
	t.Parallel()
	u := &uniqueLander{field: "phone"}
	sums, _ := importBook(t, u, false, sheet("customers", customersSharingAPhone(bulkimport.MaxRows+2, bulkimport.MaxRows+1)...))
	value := bulkimport.TakenValue("phone", "9800000000")
	want := map[string]string{value: "C1"}

	dry := u.of("customers", true)
	require.Len(t, dry, 3, "chunk 1; chunk 2, then chunk 2 again with what chunk 1 took")
	require.Nil(t, dry[0].AssumeTaken)
	require.Nil(t, dry[1].AssumeTaken)
	require.Equal(t, want, dry[2].AssumeTaken)
	require.Equal(t, dry[1].Rows, dry[2].Rows, "the same chunk")
	require.Equal(t, "import-customers", dry[2].ImportID)

	commits := u.of("customers", false)
	require.Len(t, commits, 2)
	require.Nil(t, commits[0].AssumeTaken)
	require.Equal(t, want, commits[1].AssumeTaken)

	require.Equal(t, "customers", sums[0].Kind)
	require.Equal(t, 1, sums[0].ToFix, "the repeat")
	require.Equal(t, bulkimport.MaxRows+1, sums[0].Created)

	// the account of the repeat waits: the dry run did not pass its customer, so it assumes it not
	for _, a := range u.of("customer_accounts", true) {
		require.NotContains(t, a.AssumeKeys["customers"], fmt.Sprintf("C%d", bulkimport.MaxRows+1))
	}
	require.Len(t, u.of("customer_accounts", true), 2, "a kind whose rows take nothing is sent once a chunk")
}

// Only what the chunk's own rows take is sent back, never what every earlier chunk took.
func TestImport_AssumeTakenCarriesOnlyTheChunksOwnValues(t *testing.T) {
	t.Parallel()
	u := &uniqueLander{field: "phone"}
	importBook(t, u, false, sheet("customers", customersSharingAPhone(2*bulkimport.MaxRows+1, 2*bulkimport.MaxRows+1)...))
	dry := u.of("customers", true)
	require.Len(t, dry, 4, "chunks 1 and 2 once; chunk 3 twice")
	require.Equal(t, map[string]string{bulkimport.TakenValue("phone", "9800000000"): "C1"}, dry[3].AssumeTaken)
	require.Len(t, dry[3].Rows, 1)
}

// The values sent back count toward the body limit: a chunk is cut so that its rows and every value they
// could send back fit, on the dry run as on the commit, and no row is lost or sent twice.
func TestImport_AssumeTakenStaysUnderTheBodyLimit(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("9", 1500)
	rows := keyed(bulkimport.MaxRows+50, "C", func(i int, m map[string]string) { m["phone"] = fmt.Sprintf("%s%05d", long, i) })
	rows[bulkimport.MaxRows+40]["phone"] = rows[0]["phone"]
	u := &uniqueLander{field: "phone"}
	importBook(t, u, false, sheet("customers", rows...))
	for _, dry := range []bool{true, false} {
		var keys []string
		sent := map[string]bool{}
		calls := u.of("customers", dry)
		for i, r := range calls {
			body, err := json.Marshal(r)
			require.NoError(t, err)
			require.Less(t, len(body), 960_000, "request %d (dry run %v)", i, dry)
			require.LessOrEqual(t, len(r.AssumeTaken), bulkimport.MaxAssumeTaken)
			if i+1 < len(calls) && calls[i+1].Rows[0]["source_key"] == r.Rows[0]["source_key"] {
				require.True(t, dry, "only a dry run sends a chunk again")
				continue // the chunk is sent again: the later answer is its
			}
			for _, row := range r.Rows {
				require.False(t, sent[row["source_key"]], "%s sent twice", row["source_key"])
				sent[row["source_key"]] = true
				keys = append(keys, row["source_key"])
			}
		}
		require.Len(t, keys, len(rows), "dry run %v", dry)
	}
	dry := u.of("customers", true)
	require.Equal(t, dry[0].Rows[0], dry[1].Rows[0], "the first chunk is sent again")
	require.Less(t, len(dry[1].Rows), len(dry[0].Rows), "cut so that what its rows take fits beside them")
	require.Nil(t, dry[1].AssumeTaken, "nothing an earlier chunk took")
	var repeat []client.Request
	for _, r := range u.of("customers", false) {
		if len(r.AssumeTaken) > 0 {
			repeat = append(repeat, r)
		}
	}
	require.Len(t, repeat, 1, "the commit of the chunk holding the repeat sends what the first chunk took")
}
