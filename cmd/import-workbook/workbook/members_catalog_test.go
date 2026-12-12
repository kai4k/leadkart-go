package workbook_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// rowMembers is the JSON members of a kind's row struct, in field order.
func rowMembers(t *testing.T, row any) []string {
	t.Helper()
	rt := reflect.TypeOf(row)
	out := make([]string, 0, rt.NumField())
	for i := range rt.NumField() {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		require.NotEmpty(t, name, "%s.%s has no json member", rt.Name(), rt.Field(i).Name)
		out = append(out, name)
	}
	return out
}

// sheetMembers is the members of the v1 sheet of kind, in column order (information columns left out).
func sheetMembers(t *testing.T, kind string) []string {
	t.Helper()
	for _, s := range workbook.V1() {
		if s.Key != kind {
			continue
		}
		var out []string
		for _, c := range s.Columns {
			if !c.Info() {
				out = append(out, c.Member)
			}
		}
		return out
	}
	t.Fatalf("no v1 sheet of kind %q", kind)
	return nil
}

// The tool sends each Products cell under the member the API's row decodes (preflight M8): a
// renamed member on either side fails here, not as a 400 on a customer's file.
func TestV1Members_MatchTheRowStruct_products(t *testing.T) {
	t.Parallel()
	require.ElementsMatch(t, sheetMembers(t, "products"), rowMembers(t, inventorycommand.ImportProductRow{}))
}

// As the products test, for the Batches sheet.
func TestV1Members_MatchTheRowStruct_batches(t *testing.T) {
	t.Parallel()
	require.ElementsMatch(t, sheetMembers(t, "batches"), rowMembers(t, inventorycommand.ImportBatchRow{}))
}

// Each kind the tool sends carries exactly the members the API's row schema declares (the spec's
// *ImportRow, additionalProperties false): a rename on either side fails here, not as a 400.
func TestV1Members_MatchTheSpecRows(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	rows := map[string]string{
		"customers":           "CustomerImportRow",
		"customer_accounts":   "CustomerAccountImportRow",
		"opening_receivables": "OpeningReceivableImportRow",
		"opening_payables":    "OpeningPayableImportRow",
	}
	for _, s := range workbook.V1() {
		for _, k := range s.Kinds {
			schema, ok := rows[k.Kind]
			if !ok {
				continue
			}
			var want []string
			for m := range spec.Components.Schemas[schema].Properties {
				want = append(want, m)
			}
			require.NotEmpty(t, want, schema)
			require.ElementsMatch(t, want, k.Members, k.Kind)
		}
	}
}
