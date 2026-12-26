package host_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/host"
)

// Every mutating operation of the spec is either a command-id route (money or stock) or exempted by
// name, and the spec marks exactly the former as requiring the header.
func TestCommandIDRoutes_EveryMutationIsClassified(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	exemptFile, err := os.ReadFile("testdata/command_id_exempt.txt")
	if err != nil {
		t.Fatal(err)
	}
	exempt := map[string]bool{}
	for line := range strings.Lines(string(exemptFile)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			exempt[line] = true
		}
	}

	required := host.CommandIDRoutes()
	seen := map[string]bool{}
	for path, ops := range doc.Paths {
		for method, node := range ops {
			method = strings.ToUpper(method)
			if !slices.Contains([]string{"POST", "PUT", "PATCH", "DELETE"}, method) {
				continue
			}
			var op struct {
				Parameters []map[string]any `yaml:"parameters"`
			}
			if err := node.Decode(&op); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			key := method + " " + path
			seen[key] = true
			listed := slices.Contains(required, key)
			marked := slices.ContainsFunc(op.Parameters, func(p map[string]any) bool {
				return p["$ref"] == "#/components/parameters/XCommandIdRequired"
			})
			switch {
			case listed == exempt[key]:
				t.Errorf("%s: list it in commandIDRoutes (it moves money or stock) or in testdata/command_id_exempt.txt, never both", key)
			case listed != marked:
				t.Errorf("%s: listed=%v, but openapi.yaml requires the header: %v", key, listed, marked)
			}
		}
	}
	for _, key := range slices.Concat(required, slices.Collect(maps.Keys(exempt))) {
		if !seen[key] {
			t.Errorf("%s: no such operation in openapi.yaml", key)
		}
	}
}
