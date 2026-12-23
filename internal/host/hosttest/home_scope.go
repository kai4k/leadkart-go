//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
)

// orderOnLead quotes and confirms an order for the lead and returns the order id.
func (f HTTPFixture) OrderOnLead(t *testing.T, owner RegisteredTenant, leadID string) string {
	t.Helper()
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, leadID)
	return orderID
}

// pendingNote creates the consignment note of an order (pending: waiting to be sent).
func (f HTTPFixture) PendingNote(t *testing.T, tok, orderID string) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok,
		dispatchports.CreateConsignmentNoteRequest{OrderID: orderID, CarrierName: "Speedline Cargo", BoxCount: 1, WeightGrams: 1})
	var c dispatchports.CreateConsignmentNoteResponse
	require.Equal(t, http.StatusCreated, r.Status, string(r.Body))
	require.NoError(t, json.Unmarshal(r.Body, &c))
	return c.ConsignmentNoteID
}
