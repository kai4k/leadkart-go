package ports_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// paymentCatalogue reads the wire values of the payment package's Kind and Method constants from its source, so a kind
// or a method added to the domain is in the catalogue without a list kept by hand.
func paymentCatalogue(t *testing.T) (kinds, methods []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../domain/payment/payment.go", nil, 0)
	require.NoError(t, err)
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			typ, ok := vs.Type.(*ast.Ident)
			if !ok || len(vs.Values) != 1 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			v, err := strconv.Unquote(lit.Value)
			require.NoError(t, err)
			switch typ.Name {
			case "Kind":
				kinds = append(kinds, v)
			case "Method":
				methods = append(methods, v)
			}
		}
	}
	require.NotEmpty(t, kinds, "no Kind constants read from payment.go")
	require.NotEmpty(t, methods, "no Method constants read from payment.go")
	return kinds, methods
}

// specEnum is the enum of one property of a components schema (its own properties or an allOf part's).
func specEnum(t *testing.T, spec map[string]any, schema, property string) []string {
	t.Helper()
	node := spec["components"].(map[string]any)["schemas"].(map[string]any)[schema].(map[string]any)
	parts := []any{node}
	if all, ok := node["allOf"].([]any); ok {
		parts = all
	}
	for _, p := range parts {
		props, _ := p.(map[string]any)["properties"].(map[string]any)
		if prop, ok := props[property].(map[string]any); ok {
			raw, ok := prop["enum"].([]any)
			require.True(t, ok, "%s.%s has no enum", schema, property)
			out := make([]string, len(raw))
			for i, v := range raw {
				out[i] = v.(string)
			}
			return out
		}
	}
	t.Fatalf("%s has no property %s", schema, property)
	return nil
}

func without(all []string, drop ...string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(v string) bool { return slices.Contains(drop, v) })
}

// Final contract review I2: the payment, receipt and advance-refund answers carry only the domain's kinds and methods,
// and api/openapi.yaml lists exactly those (the web's generated schemas refuse any value the enum lacks). Each read
// sends the domain value as it is; the exclusions are the domain's own refusals: a receipt is never by cheque (the
// register's), an advance refund never by order_transfer (the settlement's).
func TestPaymentEnums_AreExactlyWhatTheDomainEmits(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(specPath)
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	kinds, methods := paymentCatalogue(t)

	for _, c := range []struct {
		schema, property string
		want             []string
	}{
		{"PaymentDto", "kind", kinds},
		{"PaymentDto", "method", methods},
		{"ReceiptRowDto", "method", without(methods, "cheque")},
		{"AdvanceRefundDto", "method", without(methods, "order_transfer")},
	} {
		got := specEnum(t, spec, c.schema, c.property)
		require.ElementsMatch(t, c.want, got, "%s.%s in api/openapi.yaml against the domain", c.schema, c.property)
	}
}
