//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
// arch-test:no-synctest — real sockets and a real database
package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// Each sales record prints from the facts the bridges read, and not for a member without its permission.
func TestHTTP_SalesDocuments(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "sales-print")
	f, tok := r.F, r.Tok
	o, _, _ := r.OneLine(t, "PRINT-1", 100)
	invoiceID := hosttest.ReadOrder(t, f, tok, o.OrderID).InvoiceID
	require.NotEmpty(t, invoiceID)

	minted := f.AuthedJSON(t, http.MethodPost, o.OrderPath+"/credit-notes", tok, hosttest.CreditLine("damaged carton", 100))
	f.WantStatus(t, "credit note", minted, http.StatusCreated)
	var notes ordersports.ListCreditNotesResponse
	listed := f.AuthedJSON(t, http.MethodGet, o.OrderPath+"/credit-notes", tok, nil)
	require.NoError(t, json.Unmarshal(listed.Body, &notes))
	require.Len(t, notes.CreditNotes, 1)

	var receipts ordersports.ListReceiptsResponse
	paid := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath, tok, nil)
	require.NoError(t, json.Unmarshal(paid.Body, &receipts))
	require.NotEmpty(t, receipts.Items)

	for path, title := range map[string]string{
		"invoice/" + invoiceID:                   "Tax invoice",
		"credit-note/" + notes.CreditNotes[0].ID: "Credit note",
		"receipt/" + receipts.Items[0].ID:        "Receipt",
		"packing-slip/" + o.NoteID:               "Packing slip",
		"customer-statement/" + hosttest.ReadOrder(t, f, tok, o.OrderID).CustomerLeadID: "Statement of account",
	} {
		assert.Contains(t, f.Printed(t, tok, path), title, path)
		_, nobody := f.CreateMemberAndLogin(t, hosttest.RegisteredTenant{TenantID: r.Tid, AccessToken: tok}, "clerk-"+path[:3]+title[:1])
		denied := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/"+path, nobody, nil)
		f.WantStatus(t, "without its permission: "+path, denied, http.StatusForbidden)
	}
}
