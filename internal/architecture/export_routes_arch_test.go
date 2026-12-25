package architecture_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type specParam struct {
	Ref  string `yaml:"$ref"`
	Name string `yaml:"name"`
	In   string `yaml:"in"`
}

type specOp struct {
	Parameters []specParam `yaml:"parameters"`
}

// exportsWithoutAList are the export operations that are not a list's file.
var exportsWithoutAList = map[string]string{
	"/api/v1/purchase/job-work-returns/export":             "ITC-04 is a return picked by table and period, not the rows of a list screen",
	"/api/v1/users/{userId}/documents/{documentId}/export": "one stored employee document, not the rows of a list screen",
}

// A list's file holds what the list's screen shows, so its export takes the list's filters, and a format.
func TestArch_ExportRoutes_TakeTheirListsFilters(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ExportRoutes_TakeTheirListsFilters", checkExportRoutesTakeTheirListsFilters)
}

func checkExportRoutesTakeTheirListsFilters(t *testing.T, root, _ string) []finding {
	t.Helper()
	raw, err := readFileBytes(filepath.Join(root, "api", "openapi.yaml"))
	require.NoError(t, err)
	var spec struct {
		Paths      map[string]map[string]yaml.Node `yaml:"paths"`
		Components struct {
			Parameters map[string]specParam `yaml:"parameters"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &spec))

	query := func(path, method string) (names []string, found bool) {
		node, found := spec.Paths[path][method]
		if !found {
			return nil, false
		}
		var op specOp
		require.NoError(t, node.Decode(&op), path)
		if shared, ok := spec.Paths[path]["parameters"]; ok {
			var more []specParam
			require.NoError(t, shared.Decode(&more), path)
			op.Parameters = append(op.Parameters, more...)
		}
		for _, p := range op.Parameters {
			if p.Ref != "" {
				p = spec.Components.Parameters[p.Ref[strings.LastIndex(p.Ref, "/")+1:]]
				require.NotEmpty(t, p.Name, "%s: unresolved parameter reference", path)
			}
			if p.In == "query" {
				names = append(names, p.Name)
			}
		}
		return names, true
	}

	var out []finding
	lists := 0
	for path := range spec.Paths {
		got, isExport := query(path, "post")
		base, ok := strings.CutSuffix(path, "/export")
		if !isExport || !ok || exportsWithoutAList[path] != "" {
			continue
		}
		lists++
		want, ok := query(base, "get")
		if !ok {
			out = append(out, finding{key: path, msg: "no list operation at " + base})
			continue
		}
		want = slices.DeleteFunc(want, func(n string) bool { return n == "cursor" || n == "page_size" || n == "sort" })
		want = append(want, "format")
		// `sort` is taken but left undeclared: an operation declaring it is read as a list (listregistry).
		got = slices.DeleteFunc(got, func(n string) bool { return n == "sort" })
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			out = append(out, finding{key: path, msg: fmt.Sprintf("takes %v, its list's filters and format are %v", got, want)})
		}
	}
	require.NotZero(t, lists, "the spec lists no list export; the scan is broken")
	return out
}
