package ports

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Final review contract Minor 4: one rule on the wire for "LeadKart staff did it", CreditApplicationDto's: a boolean
// *_by_support, the operator's person never named to the company. An invoice issued and a receipt cancelled inside the
// operator scope answer issued_by_support / cancelled_by_support true and no person id; a member's answer false.
func TestSupportAuthor_IsABooleanNeverThePerson(t *testing.T) {
	t.Parallel()
	person := uuid.NewString()
	for _, c := range []struct {
		name, key string
		dto       func(operator string) any
	}{
		{"invoice", "issued_by_support", func(op string) any { return invoiceToDto(query.InvoiceView{IssuedByOperatorPersonID: op}) }},
		{"receipt", "cancelled_by_support", func(op string) any {
			return receiptToDto(query.ReceiptView{CancelledByOperatorPersonID: op})
		}},
	} {
		for op, want := range map[string]bool{person: true, "": false} {
			raw, err := json.Marshal(c.dto(op))
			require.NoError(t, err)
			require.NotContains(t, string(raw), "operator_person", "%s: the person is never on the wire", c.name)
			var got map[string]any
			require.NoError(t, json.Unmarshal(raw, &got))
			require.Equal(t, want, got[c.key], "%s %s", c.name, c.key)
		}
	}

	raw, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for schema, key := range map[string]string{"InvoiceDto": "issued_by_support", "ReceiptDto": "cancelled_by_support"} {
		body, err := yaml.Marshal(schemas[schema])
		require.NoError(t, err)
		require.NotContains(t, string(body), "operator_person_id", "%s names no person", schema)
		require.Contains(t, string(body), key, "%s carries %s", schema, key)
	}
}

// Final review contract Minor 5: an opening takes no payments (its money comes by credit applications), so its
// received_paise was 0 for good; OpeningReceivableDto no longer carries it, in the answer or in api/openapi.yaml.
func TestOpeningReceivableDto_CarriesNoReceived(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(openingReceivableToDto(query.OpeningReceivableView{OpenPaise: 5_000, AppliedInPaise: 2_000, OutstandingPaise: 3_000}))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "received_paise")

	spec, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(spec, &doc))
	body, err := yaml.Marshal(doc["components"].(map[string]any)["schemas"].(map[string]any)["OpeningReceivableDto"])
	require.NoError(t, err)
	require.NotContains(t, string(body), "received_paise")
	require.NotContains(t, string(body), "− received", "the outstanding adds up without it")
}
