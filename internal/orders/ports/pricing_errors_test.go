package ports

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// missingFieldBody is the members of the 422 missing_field problem the web reads (the RFC 9457 type
// and title are httpanswer's, asserted there).
type missingFieldBody struct {
	Error   string `json:"error"`
	Status  int    `json:"status"`
	Missing struct {
		Kind       string `json:"kind"`
		RecordID   string `json:"record_id"`
		RecordName string `json:"record_name"`
		Field      string `json:"field"`
		Action     string `json:"action"`
	} `json:"missing"`
	Errors map[string][]string `json:"errors"`
}

// A quotation line whose product misses a field a quote needs answers the one problem of an action
// stopped by a missing field (Ruling 10: it replaces product_hsn_missing, customer_state_missing and
// company_gstin_missing): it names the record to link to, the field to add and the action, and the
// errors extension names the line.
func TestOrdersHTTP_MissingFieldProblem(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p1 := uuid.NewString()
	catalog := quotationtest.NewFakeCatalog()
	noHSN := quotationtest.DefaultPrice(p1)
	noHSN.Name, noHSN.HSN = "NEMOCIN 500 INJ", ""
	catalog.Prices[p1] = noHSN

	w := newBodyIDWorld()
	now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
	w.app.Commands = app.Commands{CreateQuotation: command.NewCreateQuotationHandler(inlineUoW{}, w.repo, documentnumbertest.NewFakeAllocator(),
		catalog, quotationtest.Policy{}, quotationtest.SupplyStates{}, standard30{}, now, func() quotation.ID { return quotation.ID(uuid.NewString()) })}

	rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody(uuid.NewString(), p1), "")

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var body missingFieldBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "missing_field", body.Error)
	require.Equal(t, http.StatusUnprocessableEntity, body.Status)
	require.Equal(t, "product", body.Missing.Kind)
	require.Equal(t, p1, body.Missing.RecordID)
	require.Equal(t, "NEMOCIN 500 INJ", body.Missing.RecordName)
	require.Equal(t, "hsn_code", body.Missing.Field)
	require.Equal(t, "quoting", body.Missing.Action)
	require.Equal(t, map[string][]string{"items[0].product_id": {"missing_field"}}, body.Errors)
	require.Empty(t, w.repo.Store, "a refused quotation stores nothing")
}

// GOR-I1, GOR-I2: a customer without a recorded state is 422 missing_field on customer_lead_id; a
// company without a GSTIN is 422 missing_field naming the company. Neither is a bare 422
// validation_failed, and neither is answered as a supply within the state.
func TestOrdersHTTP_TheSupplyPartiesAreNamed(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, tc := range map[string]struct {
		states quotationtest.SupplyStates
		kind   string
		field  string
		errors map[string][]string
	}{
		"customer state": {quotationtest.SupplyStates{NoCustomerState: true}, "customer", "state_code", map[string][]string{"customer_lead_id": {"missing_field"}}},
		"company gstin":  {quotationtest.SupplyStates{NoGSTIN: true}, "company", "gstin", nil},
	} {
		w := newBodyIDWorld()
		now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
		w.app.Commands = app.Commands{CreateQuotation: command.NewCreateQuotationHandler(inlineUoW{}, w.repo, documentnumbertest.NewFakeAllocator(),
			quotationtest.NewFakeCatalog(), quotationtest.Policy{}, tc.states, standard30{}, now, func() quotation.ID { return quotation.ID(uuid.NewString()) })}

		rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody(uuid.NewString(), uuid.NewString()), "")

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, name)
		var body missingFieldBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), name)
		require.Equal(t, "missing_field", body.Error, name)
		require.Equal(t, tc.kind, body.Missing.Kind, name)
		require.Equal(t, tc.field, body.Missing.Field, name)
		require.Equal(t, "quoting", body.Missing.Action, name)
		require.Equal(t, tc.errors, body.Errors, name)
	}
}
