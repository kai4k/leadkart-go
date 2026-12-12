// event_schema_arch_test.go — I6, design §4.7, ADR 0082: every integration-event topic stays v1
// and its wire shape is pinned in testdata/released_events.txt. From the baseline (Task X6) on,
// only an optional field may be added; anything else needs a new topic version in the same commit.

package architecture_test

import (
	"fmt"
	"go/ast"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	companysettingsevents "github.com/leadkart/leadkart-go/internal/companysettings/integrationevents"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// eventBaselinePending is the golden file's header marker until X6 records the baseline.
const eventBaselinePending = "LK_EVENTS_BASELINE_PENDING"

// topicer is what every module's Event interface has in common.
type topicer interface{ Topic() string }

func eventsOf[E topicer](events []E) []topicer {
	out := make([]topicer, len(events))
	for i, e := range events {
		out[i] = e
	}
	return out
}

// currentEventSchemas reflects over every module's registered events, by topic.
func currentEventSchemas(t *testing.T) map[string]eventSchema {
	t.Helper()
	catalogues := map[string][]topicer{
		"companysettings": eventsOf(companysettingsevents.Catalogue()),
		"crm":             eventsOf(crmevents.Catalogue()),
		"dispatch":        eventsOf(dispatchevents.Catalogue()),
		"identity":        eventsOf(identityevents.Catalogue()),
		"imports":         eventsOf(importsevents.Catalogue()),
		"inventory":       eventsOf(inventoryevents.Catalogue()),
		"orders":          eventsOf(ordersevents.Catalogue()),
		"platform":        eventsOf(platformevents.Catalogue()),
		"purchase":        eventsOf(purchaseevents.Catalogue()),
		"tasks":           eventsOf(tasksevents.Catalogue()),
	}
	// A module with an integrationevents package that is not listed here would have its topics
	// unpinned for ever: the list must equal the modules that have one.
	var withEvents []string
	for _, mod := range modulesUnderInternal(t) {
		if _, err := os.Stat(filepath.Join(internalDir(t), mod, "integrationevents")); err == nil {
			withEvents = append(withEvents, mod)
		}
	}
	listed := slices.Sorted(maps.Keys(catalogues))
	require.Equal(t, slices.Sorted(slices.Values(withEvents)), listed, "add the new module's Catalogue() to currentEventSchemas so its topics are pinned")
	out := map[string]eventSchema{}
	for _, all := range catalogues {
		for _, e := range all {
			topic := e.Topic()
			require.NotContains(t, out, topic, "two registered events share the topic %s", topic)
			out[topic] = schemaOf(e)
		}
	}
	require.NotEmpty(t, out, "no integration events registered: registry init order broken?")
	return out
}

func goldenPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(internalDir(t), "architecture", "testdata", "released_events.txt")
}

func readGolden(t *testing.T, path string) (lines []string, pending bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	for line := range strings.Lines(string(b)) {
		line = strings.TrimRight(line, "\r\n")
		lines = append(lines, line)
		if strings.HasPrefix(line, "#") && strings.Contains(line, eventBaselinePending) {
			pending = true
		}
	}
	return lines, pending
}

const goldenHeader = `# Released integration-event schemas (ADR 0082, design §4.7).
# One line per field: topic field json-type required|optional. A trailing ? on the type is nullable;
# [] is an array element, {} a map value, $ the event itself.
# Record: LK_RECORD_EVENTS=1 go test -run '^TestArch_ReleasedEventSchemasAreStable$' ./internal/architecture
`

// TestArch_ReleasedEventSchemasAreStable pins every topic's wire shape. Until Task X6 records
// the baseline the file is empty and carries LK_EVENTS_BASELINE_PENDING in its header; X6 removes
// that header, and from then on only an optional field may appear without a new topic version.
func TestArch_ReleasedEventSchemasAreStable(t *testing.T) {
	t.Parallel()

	t.Run("negative_fixture_fails", func(t *testing.T) {
		dir := fixtureRoot(t, "TestArch_ReleasedEventSchemasAreStable")
		pinnedLines, _ := readGolden(t, filepath.Join(dir, "golden.txt"))
		currentLines, _ := readGolden(t, filepath.Join(dir, "current.txt"))
		pinned, err := parseSchemaLines(pinnedLines)
		require.NoError(t, err)
		current, err := parseSchemaLines(currentLines)
		require.NoError(t, err)
		breaking, additions := schemaDiff(pinned, current)
		want, _ := readGolden(t, filepath.Join(dir, "want.txt"))
		for _, w := range want {
			if w = strings.TrimSpace(w); w != "" {
				require.Contains(t, breaking, w, "the gate misses the fixture's breaking change")
			}
		}
		require.Len(t, breaking, 7, "the fixture holds seven breaking changes")
		require.Equal(t, []string{"crm.lead_created.v1: new optional field note"}, additions)
	})

	path := goldenPath(t)
	golden, pending := readGolden(t, path)
	pinned, err := parseSchemaLines(golden)
	require.NoError(t, err)
	current := currentEventSchemas(t)

	if os.Getenv("LK_RECORD_EVENTS") == "1" {
		breaking, _ := schemaDiff(pinned, current)
		require.Empty(t, breaking, "record mode refuses a breaking change: add a new topic version instead")
		require.NoError(t, os.WriteFile(path, []byte(goldenHeader+strings.Join(schemaLines(current), "\n")+"\n"), 0o600))
		return
	}

	proceed, err := goldenState(pinned, pending)
	require.NoError(t, err)
	if !proceed {
		t.Log("event-schema baseline pending (Task X6): the gate compares nothing yet")
		return
	}
	breaking, additions := schemaDiff(pinned, current)
	require.Empty(t, breaking, "released events changed in a breaking way; a breaking change needs a new topic version (ADR 0082)")
	require.Empty(t, additions, "unrecorded additions: run with LK_RECORD_EVENTS=1 to append them")
}

// TestArch_EveryEventTopicIsPinned fails on a registered topic the golden file does not hold.
// Until X6 records the baseline the same pending-header rule as the stability gate applies.
func TestArch_EveryEventTopicIsPinned(t *testing.T) {
	t.Parallel()

	t.Run("negative_fixture_fails", func(t *testing.T) {
		dir := fixtureRoot(t, "TestArch_EveryEventTopicIsPinned")
		lines, _ := readGolden(t, filepath.Join(dir, "golden.txt"))
		pinned, err := parseSchemaLines(lines)
		require.NoError(t, err)
		require.NotEmpty(t, unpinnedTopics(pinned, map[string]eventSchema{"crm.unpinned.v1": {schemaRoot: {typ: "object"}}}))
	})

	golden, pending := readGolden(t, goldenPath(t))
	pinned, err := parseSchemaLines(golden)
	require.NoError(t, err)
	proceed, err := goldenState(pinned, pending)
	require.NoError(t, err)
	if !proceed {
		return
	}
	require.Empty(t, unpinnedTopics(pinned, currentEventSchemas(t)), "topics missing from testdata/released_events.txt: record them with LK_RECORD_EVENTS=1")
}

// goldenState says whether the golden file can be compared against: an empty file is acceptable only
// while it carries the pending marker, and a baseline must not carry it.
func goldenState(pinned map[string]eventSchema, pending bool) (proceed bool, err error) {
	switch {
	case len(pinned) == 0 && pending:
		return false, nil
	case len(pinned) == 0:
		return false, fmt.Errorf("the golden file holds no schema and no %s header: record the baseline with LK_RECORD_EVENTS=1", eventBaselinePending)
	case pending:
		return false, fmt.Errorf("the golden file holds a baseline: remove the %s header line", eventBaselinePending)
	}
	return true, nil
}

func unpinnedTopics(pinned, current map[string]eventSchema) []string {
	var out []string
	for topic := range current {
		if _, ok := pinned[topic]; !ok {
			out = append(out, topic)
		}
	}
	return out
}

type schemaFixtureItem struct {
	SupplierID uuid.UUID  `json:"supplier_id"`
	Qty        int64      `json:"qty,omitzero"`
	Note       *string    `json:"note"`
	When       *time.Time `json:"when,omitempty"`
}

type schemaFixtureEvent struct {
	Items                 []schemaFixtureItem          `json:"items"`
	Loose                 map[string][]string          `json:"loose,omitzero"`
	Maybe                 *schemaFixtureItem           `json:"maybe,omitzero"`
	Raw                   []byte                       `json:"raw"`
	Anything              any                          `json:"anything"`
	Skipped               string                       `json:"-"`
	Hidden                string                       `json:"hidden"`
	private               string                       //nolint:unused // proves unexported fields stay off the wire
	schemaFixtureEmbedded                              //nolint:unused // embedded: flattened
	Nested                map[string]schemaFixtureItem `json:"nested"`
	Matrix                [][]int                      `json:"matrix"`
	Self                  *schemaFixtureEvent          `json:"self,omitzero"`
}

type schemaFixtureEmbedded struct {
	Shared string `json:"shared,omitzero"`
}

func TestEventSchema_NestedSlicesPointersAndOmitzero(t *testing.T) {
	t.Parallel()
	got := schemaOf(schemaFixtureEvent{})
	want := eventSchema{
		"$":                    {typ: "object"},
		"items":                {typ: "array"},
		"items[]":              {typ: "object"},
		"items[].supplier_id":  {typ: "string"},
		"items[].qty":          {typ: "integer", optional: true},
		"items[].note":         {typ: "string?"},
		"items[].when":         {typ: "string?", optional: true},
		"loose":                {typ: "map", optional: true},
		"loose{}":              {typ: "array"},
		"loose{}[]":            {typ: "string"},
		"maybe":                {typ: "object?", optional: true},
		"maybe.supplier_id":    {typ: "string"},
		"maybe.qty":            {typ: "integer", optional: true},
		"maybe.note":           {typ: "string?"},
		"maybe.when":           {typ: "string?", optional: true},
		"raw":                  {typ: "string"},
		"anything":             {typ: "any"},
		"hidden":               {typ: "string"},
		"shared":               {typ: "string", optional: true},
		"nested":               {typ: "map"},
		"nested{}":             {typ: "object"},
		"nested{}.supplier_id": {typ: "string"},
		"nested{}.qty":         {typ: "integer", optional: true},
		"nested{}.note":        {typ: "string?"},
		"nested{}.when":        {typ: "string?", optional: true},
		"matrix":               {typ: "array"},
		"matrix[]":             {typ: "array"},
		"matrix[][]":           {typ: "integer"},
		"self":                 {typ: "object?", optional: true},
	}
	for path, f := range want {
		require.Contains(t, got, path)
		require.Equal(t, f, got[path], path)
	}
	require.NotContains(t, got, "Skipped")
	require.NotContains(t, got, "private")
	require.NotContains(t, got, "self.items", "a recursive type is walked once")
}

func TestEventSchema_RecordRefusesABreakingChange(t *testing.T) {
	t.Parallel()
	pinned := map[string]eventSchema{"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string"}, "y": {typ: "integer", optional: true}}}
	for name, current := range map[string]map[string]eventSchema{
		"removed field":        {"t.a.v1": {"$": {typ: "object"}, "y": {typ: "integer", optional: true}}},
		"renamed field":        {"t.a.v1": {"$": {typ: "object"}, "x2": {typ: "string"}, "y": {typ: "integer", optional: true}}},
		"changed type":         {"t.a.v1": {"$": {typ: "object"}, "x": {typ: "integer"}, "y": {typ: "integer", optional: true}}},
		"required to optional": {"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string", optional: true}, "y": {typ: "integer", optional: true}}},
		"optional to required": {"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string"}, "y": {typ: "integer"}}},
		"removed topic":        {},
		"new required":         {"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string"}, "y": {typ: "integer", optional: true}, "z": {typ: "string"}}},
		"nullable gained":      {"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string?"}, "y": {typ: "integer", optional: true}}},
	} {
		breaking, _ := schemaDiff(pinned, current)
		require.NotEmpty(t, breaking, name)
	}
}

func TestEventSchema_AddingAnOptionalFieldIsNotBreaking(t *testing.T) {
	t.Parallel()
	pinned := map[string]eventSchema{"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string"}}}
	current := map[string]eventSchema{
		"t.a.v1": {"$": {typ: "object"}, "x": {typ: "string"}, "z": {typ: "string", optional: true}},
		"t.b.v1": {"$": {typ: "object"}},
	}
	breaking, additions := schemaDiff(pinned, current)
	require.Empty(t, breaking)
	require.Equal(t, []string{"t.a.v1: new optional field z", "t.b.v1: new topic"}, additions)

	round, err := parseSchemaLines(schemaLines(current))
	require.NoError(t, err)
	require.Equal(t, current, round, "the golden lines round-trip")

	t.Run("optional composites", func(t *testing.T) {
		t.Parallel()
		type event struct {
			X    string               `json:"x"`
			List []struct{ A string } `json:"list,omitzero"`
			Meta *struct{ B string }  `json:"meta,omitzero"`
			By   map[string][]string  `json:"by,omitzero"`
		}
		type old struct {
			X string `json:"x"`
		}
		breaking, additions := schemaDiff(map[string]eventSchema{"t.a.v1": schemaOf(old{})}, map[string]eventSchema{"t.a.v1": schemaOf(event{})})
		require.Empty(t, breaking)
		require.NotEmpty(t, additions)
	})

	t.Run("a required member under a pinned parent stays breaking", func(t *testing.T) {
		t.Parallel()
		type oldItem struct{ A string }
		type newItem struct{ A, B string }
		type old struct {
			Items []oldItem `json:"items"`
		}
		type next struct {
			Items []newItem `json:"items"`
		}
		breaking, _ := schemaDiff(map[string]eventSchema{"t.a.v1": schemaOf(old{})}, map[string]eventSchema{"t.a.v1": schemaOf(next{})})
		require.Len(t, breaking, 1)
	})

	t.Run("omitempty on a struct or array is not optional", func(t *testing.T) {
		t.Parallel()
		type event struct {
			ID   uuid.UUID `json:"id,omitempty"`
			When time.Time `json:"when,omitempty"`
			Name string    `json:"name,omitempty"`
		}
		s := schemaOf(event{})
		require.False(t, s["id"].optional)
		require.False(t, s["when"].optional)
		require.True(t, s["name"].optional)
	})
}

// TestArch_CatalogueIsForTheSchemaGateOnly fails on production code that calls an
// integrationevents Catalogue(): the registries are exported for the event-schema gate (ADR 0082)
// and for nothing else.
func TestArch_CatalogueIsForTheSchemaGateOnly(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_CatalogueIsForTheSchemaGateOnly", checkCatalogueIsForTheSchemaGateOnly)
}

func checkCatalogueIsForTheSchemaGateOnly(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, top := range []string{"internal", "cmd"} {
		walkSources(t, root, top, ext, false, func(rel string, src []byte) {
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Catalogue" {
					out = append(out, finding{key: rel, msg: "the event catalogue is for the schema gate in internal/architecture only"})
				}
				return true
			})
		})
	}
	return out
}

func TestGoldenState_ThePendingMarkerAndTheBaselineExcludeEachOther(t *testing.T) {
	t.Parallel()
	one := map[string]eventSchema{"t.a.v1": {schemaRoot: {typ: "object"}}}
	for name, c := range map[string]struct {
		pinned  map[string]eventSchema
		pending bool
		proceed bool
		fails   bool
	}{
		"empty and pending":    {nil, true, false, false},
		"empty, no marker":     {nil, false, false, true},
		"baseline and pending": {one, true, false, true},
		"baseline, no marker":  {one, false, true, false},
	} {
		proceed, err := goldenState(c.pinned, c.pending)
		require.Equal(t, c.proceed, proceed, name)
		require.Equal(t, c.fails, err != nil, name)
	}
}

// TestArch_EventTypesLiveInIntegrationEvents fails on a method `Topic() string` outside
// internal/<module>/integrationevents: an event type published from anywhere else is never
// reflected by the schema gate, so it would stay unpinned (ADR 0082).
func TestArch_EventTypesLiveInIntegrationEvents(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_EventTypesLiveInIntegrationEvents", checkEventTypesLiveInIntegrationEvents)
}

func checkEventTypesLiveInIntegrationEvents(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, top := range []string{"internal", "cmd"} {
		walkSources(t, root, top, ext, false, func(rel string, src []byte) {
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			dir := path.Dir(rel)
			if mod, rest, ok := internalModuleOf(goModule + rel); ok && mod != "" && path.Dir(rest) == "integrationevents" {
				return
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || fd.Name.Name != "Topic" || fd.Type.Params.NumFields() != 0 || fd.Type.Results.NumFields() != 1 {
					continue
				}
				if id, ok := fd.Type.Results.List[0].Type.(*ast.Ident); ok && id.Name == "string" {
					out = append(out, finding{key: rel + ":" + dir, msg: "an event type with Topic() lives in internal/<module>/integrationevents, where the schema gate reflects it"})
				}
			}
		})
	}
	return out
}
