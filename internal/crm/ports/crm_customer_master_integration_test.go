//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().

// The customer billing block on the wired stack: a GSTIN fills the state and the PAN on create, email
// and PAN are edited by hand, a disagreeing state or PAN is refused at its field, and a create sent
// twice under one X-Command-Id writes one lead.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_CRM_CreateAndEditCustomerMaster(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t) // behind the public chain: the replay needs the idempotency inbox
	owner := f.RegisterAndLogin(t, "custmaster")
	tok := owner.AccessToken

	created := f.SendOnceThenReplay(t, http.MethodPost, "/api/v1/crm/leads", tok, "0190f1e2-0000-7000-8000-00000000d0c9",
		crmports.CreateLeadRequest{
			ContactName: "Sharma Medical Store", PhoneE164: "+919876543210", City: "Pune", Pincode: "411001",
			GSTIN: "27aapfu0939f1zv", AddressLine1: "Shop 4", AddressLine2: "MG Road",
			DrugLicenceNumbers: "20B-1, 21B-1", ContactPerson: "Ravi",
		}, http.StatusCreated)
	var id crmports.CreateLeadResponse
	require.NoError(t, json.Unmarshal(created.Body, &id))
	path := "/api/v1/crm/leads/" + id.ID

	lead := func(r hosttest.HttpResp) (out crmports.LeadDto) {
		t.Helper()
		require.Equal(t, http.StatusOK, r.Status, "%s", r.Body)
		require.NoError(t, json.Unmarshal(r.Body, &out))
		return out
	}
	got := lead(f.AuthedJSON(t, http.MethodGet, path, tok, nil))
	require.Equal(t, []string{"27", "27AAPFU0939F1ZV", "AAPFU0939F", "Shop 4", "MG Road", "20B-1, 21B-1", "Ravi", ""},
		[]string{got.StateCode, got.GSTIN, got.PanNumber, got.AddressLine1, got.AddressLine2, got.DrugLicenceNumbers, got.ContactPerson, got.Email})

	email, noPAN := " accounts@sharma.test ", ""
	got = lead(f.AuthedJSON(t, http.MethodPatch, path, tok, crmports.UpdateLeadRequest{Email: &email, PanNumber: &noPAN}))
	require.Equal(t, "accounts@sharma.test", got.Email)
	require.Equal(t, "AAPFU0939F", got.PanNumber, "a lead with a GSTIN keeps the GSTIN's PAN")

	refused := func(r hosttest.HttpResp, field, code string) {
		t.Helper()
		var p struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		require.Equal(t, http.StatusUnprocessableEntity, r.Status, "%s", r.Body)
		require.NoError(t, json.Unmarshal(r.Body, &p))
		require.Equal(t, "validation_failed", p.Error)
		require.Equal(t, map[string][]string{field: {code}}, p.Errors)
	}
	state, pan, badEmail := "29", "AAACA1234F", "a@b@c"
	refused(f.AuthedJSON(t, http.MethodPatch, path, tok, crmports.UpdateLeadRequest{StateCode: &state}), "state_code", "gstin_state_mismatch")
	refused(f.AuthedJSON(t, http.MethodPatch, path, tok, crmports.UpdateLeadRequest{PanNumber: &pan}), "pan_number", "gstin_pan_mismatch")
	refused(f.AuthedJSON(t, http.MethodPatch, path, tok, crmports.UpdateLeadRequest{Email: &badEmail}), "email", "invalid")
	refused(f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, crmports.CreateLeadRequest{
		ContactName: "Gupta Pharma", PhoneE164: "+919876543211", Pincode: "411001", PanNumber: "nope",
	}), "pan_number", "invalid")
}
