package architecture_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// Closed lists Go keeps in code and the spec repeats as an enum must stay one list: a code added on one
// side only is a value the web cannot send, or one Go refuses after the web offered it.

// specEnum returns the enum of components.schemas.<schema> as strings.
func specEnum(t *testing.T, schema string) []string {
	t.Helper()
	comps, _ := loadSpec(t)["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	s, ok := schemas[schema].(map[string]any)
	if !ok {
		t.Fatalf("openapi.yaml: no components.schemas.%s", schema)
	}
	raw, _ := s["enum"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		str, ok := v.(string)
		if !ok {
			t.Fatalf("openapi.yaml: %s enum value %v is not a string", schema, v)
		}
		out = append(out, str)
	}
	return out
}

// specPropertyEnum returns the enum at components.schemas.<schema>.properties.<path...> (each step a
// property name) as strings.
func specPropertyEnum(t *testing.T, schema string, path ...string) []string {
	t.Helper()
	comps, _ := loadSpec(t)["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	node, ok := schemas[schema].(map[string]any)
	if !ok {
		t.Fatalf("openapi.yaml: no components.schemas.%s", schema)
	}
	for _, p := range path {
		props, _ := node["properties"].(map[string]any)
		if node, ok = props[p].(map[string]any); !ok {
			t.Fatalf("openapi.yaml: %s has no property %v", schema, path)
		}
	}
	raw, _ := node["enum"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// arch-test:no-negative-fixture (a comparison of two lists; a fixture would be a second spec file)
// GOR-M8: the spec's notification target kinds are notification.TargetKinds, no more, no fewer.
func TestArch_SpecNotificationTargetKindsAreTargetKinds(t *testing.T) {
	t.Parallel()
	got := specPropertyEnum(t, "NotificationDto", "target", "kind")
	want := notification.TargetKinds()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("NotificationDto.target.kind enum %v, want notification.TargetKinds() %v", got, want)
	}
}

// arch-test:no-negative-fixture (a comparison of two lists; a fixture would be a second spec file)
// GOR-I1: GstStateCode is the list a customer's state is picked from, common/gststate.Current.
func TestArch_SpecGstStateCodesAreTheCurrentStates(t *testing.T) {
	t.Parallel()
	want := make([]string, 0)
	for _, s := range gststate.Current() {
		want = append(want, s.GSTCode)
	}
	got := specEnum(t, "GstStateCode")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("GstStateCode enum %v, want gststate.Current() %v", got, want)
	}
}

// arch-test:no-negative-fixture (a comparison of two lists; a fixture would be a second spec file)
// Conformance design §5 row 1: ImportKind is bulkimport.Kinds(), the closed list of import kinds the
// import log, the inbox and data completeness name.
func TestArch_SpecImportKindsAreBulkimportKinds(t *testing.T) {
	t.Parallel()
	want := make([]string, 0)
	for _, k := range bulkimport.Kinds() {
		want = append(want, string(k))
	}
	got := specEnum(t, "ImportKind")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ImportKind enum %v, want bulkimport.Kinds() %v", got, want)
	}
}

// arch-test:no-negative-fixture (a presence check over the one spec file)
// Conformance design §5: the import contract's components land before the routes that use them, so the
// web can generate types while the module lanes build the handlers.
func TestArch_SpecImportContractComponentsExist(t *testing.T) {
	t.Parallel()
	comps, _ := loadSpec(t)["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	for _, name := range []string{
		"ImportKind", "BulkRetryRequest", "BulkRetryAnswer",
		"CustomerImportRow", "CustomerAccountImportRow",
		"OpeningReceivableImportRow", "OpeningPayableImportRow", "InboxRowEditRequest",
	} {
		if _, ok := schemas[name].(map[string]any); !ok {
			t.Errorf("openapi.yaml: no components.schemas.%s", name)
		}
	}
}

// arch-test:no-negative-fixture (a comparison of two lists; a fixture would be a second spec file)
// Conformance design §5 row 1 (review L0 round 1): ImportRowKind is the kinds that land row by row
// (bulkimport Kind.LandsPerRow): the kinds an inbox row, its children and data completeness's to_fix
// name, and the inbox's kind filter takes.
func TestArch_SpecImportRowKindsAreThePerRowKinds(t *testing.T) {
	t.Parallel()
	want := make([]string, 0)
	for _, k := range bulkimport.Kinds() {
		if k.LandsPerRow() {
			want = append(want, string(k))
		}
	}
	got := specEnum(t, "ImportRowKind")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ImportRowKind enum %v, want the per-row bulkimport kinds %v", got, want)
	}
}

// arch-test:no-negative-fixture (a walk of the one spec file; the fixture would be a second spec)
// Review L0 round 1: an import kind list lives in two components only, ImportKind and ImportRowKind;
// every other place refers to one of them, so the next kind is added once. An inline enum holding two
// or more import kinds anywhere else in the spec fails.
func TestArch_SpecImportKindListsAreComponents(t *testing.T) {
	t.Parallel()
	kinds := map[string]bool{}
	for _, k := range bulkimport.Kinds() {
		kinds[string(k)] = true
	}
	// opening_bills, the kind the conformance redesign deleted, counts too: a stale copy still holds it.
	kinds["opening_bills"] = true
	// arch-relaxation: TestArch_SpecImportKindListsAreComponents | The two import kind lists the spec holds as components; any other inline copy fails.
	allowed := map[string]bool{
		"components/schemas/ImportKind":    true,
		"components/schemas/ImportRowKind": true,
	}
	var walk func(node any, at string)
	walk = func(node any, at string) {
		switch n := node.(type) {
		case map[string]any:
			if raw, ok := n["enum"].([]any); ok && !allowed[at] {
				held := 0
				for _, v := range raw {
					if s, ok := v.(string); ok && kinds[s] {
						held++
					}
				}
				if held >= 2 {
					t.Errorf("openapi.yaml %s: an inline import kind enum %v; $ref ImportKind or ImportRowKind", at, raw)
				}
			}
			for k, v := range n {
				walk(v, at+"/"+k)
			}
		case []any:
			for i, v := range n {
				walk(v, at+"/"+strconv.Itoa(i))
			}
		}
	}
	for k, v := range loadSpec(t) {
		walk(v, k)
	}
}
