package architecture_test

import (
	"slices"
	"testing"
)

// Review M-3 (round 2): each construction rule of the typed ListSpec scan owns its fixture. With one
// rule turned off, exactly that rule's fixture findings go missing and nothing else changes, so a
// broken rule cannot hide behind another rule's finding in the same file.
func TestListSpecConstructionRules_EachOwnsItsFixture(t *testing.T) {
	t.Parallel()
	const gate = "TestArch_EveryListSpecsIsRegistered"
	root := fixtureRoot(t, gate)
	full := findingKeys(scanListSpecs(t, root, fixtureExt, ""))
	for rule, owned := range map[string][]string{
		ruleLiteral: {
			"cmd/api/lists.go:ListSpec-literal-outside-listspecs.go",
			"internal/dispatch/ports/dot.go:ListSpec-literal-outside-listspecs.go",
			"internal/platform/app/query/specs.go:ListSpec-literal-outside-listspecs.go",
			"internal/platform/ports/browse_spec.go:ListSpec-literal-outside-listspecs.go",
			"internal/purchase/ports/elided.go:ListSpec-literal-outside-listspecs.go",
			"internal/tasks/ports/http.go:ListSpec-literal-outside-listspecs.go", // its stray ListSpecs builds one
		},
		ruleNew:        {"internal/imports/ports/new.go:ListSpec-new-outside-listspecs.go"},
		ruleConversion: {"internal/imports/ports/conversion.go:ListSpec-conversion-outside-listspecs.go"},
		ruleVar: {
			"internal/imports/ports/var.go:ListSpec-var-outside-listspecs.go",
			"internal/platform/ports/browse_spec.go:ListSpec-var-outside-listspecs.go",
		},
		ruleField:    {"internal/imports/ports/field.go:ListSpec-field-outside-listspecs.go"},
		ruleAlias:    {"internal/inventory/ports/alias.go:ListSpec-alias-outside-listspecs.go"},
		ruleTypeCopy: {"internal/inventory/ports/copy.go:ListSpec-typecopy-outside-listspecs.go"},
		ruleBuilder: {
			"internal/orders/app/query/table.go:ListSpec-builder-outside-listspecs.go",
			"internal/platform/ports/browse.go:ListSpec-builder-outside-listspecs.go",
		},
		ruleWrite: {
			"internal/purchase/ports/write_copy.go:ListSpec-write-outside-listspecs.go",
			"internal/purchase/ports/write_param.go:ListSpec-write-outside-listspecs.go",
		},
		ruleOrphanVar:  {"internal/crm/ports/listspecs.go:forgotten-not-in-ListSpecs"},
		ruleOrphanFunc: {"internal/notifications/ports/listspecs.go:hiddenSpec-not-in-ListSpecs"},
		ruleKernelVar:  {"internal/common/presets/presets.go:ListSpec-var-in-internal-common"},
		ruleTransitive: {"internal/orders/app/query/table.go:ListSpec-builder-outside-listspecs.go"},
	} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			without := findingKeys(scanListSpecs(t, root, fixtureExt, rule))
			var missing, extra []string
			for k := range full {
				if !without[k] {
					missing = append(missing, k)
				}
			}
			for k := range without {
				if !full[k] {
					extra = append(extra, k)
				}
			}
			slices.Sort(missing)
			slices.Sort(owned)
			if !slices.Equal(missing, owned) || len(extra) > 0 {
				t.Errorf("rule %s off: missing %q, want exactly %q; new findings %q", rule, missing, owned, extra)
			}
		})
	}
}

func findingKeys(fs []finding) map[string]bool {
	out := make(map[string]bool, len(fs))
	for _, f := range fs {
		out[f.key] = true
	}
	return out
}
