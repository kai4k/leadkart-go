//go:build integration

// arch-test:no-timeout-needed — every request uses the test context against the package's shared container.

package host_test

import (
	"net/http"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// Contacts, licences, duplicates and merge through the real wiring; the survivor's history carries the loser's writes.
func TestHTTP_CrmDepth_ContactsLicencesDuplicatesMerge(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "crmdepth")
	call := func(method, path string, body any) (int, []byte) {
		got := f.AuthedJSON(t, method, "/api/v1/crm/"+path, owner.AccessToken, body)
		return got.Status, got.Body
	}
	create := func(name, phone string) string {
		status, body := call(http.MethodPost, "leads", crmports.CreateLeadRequest{ContactName: name, PhoneE164: phone, City: "Indore", Pincode: "452001", BusinessType: "PCD"})
		if status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, status, body)
		}
		return hosttest.DecodeInto[crmports.CreateLeadResponse](t, body).ID
	}
	winner, loser := create("Sharma Medicals", "+919876500081"), create("Sharma Medicals", "+919876500082")

	status, body := call(http.MethodGet, "leads/"+winner+"/duplicates", nil)
	if status != http.StatusOK || len(hosttest.DecodeInto[crmports.LeadDuplicatesResponse](t, body).Items) != 1 {
		t.Fatalf("duplicates: %d %s", status, body)
	}
	status, body = call(http.MethodGet, "lead-duplicates?phone=%2B919876500082", nil)
	if status != http.StatusOK || len(hosttest.DecodeInto[crmports.LeadDuplicatesResponse](t, body).Items) != 1 {
		t.Fatalf("duplicates of details: %d %s", status, body)
	}

	status, body = call(http.MethodPost, "leads/"+loser+"/contacts", crmports.LeadContactRequest{Name: "Ravi", PhoneE164: "+919876500083"})
	if status != http.StatusCreated {
		t.Fatalf("add contact: %d %s", status, body)
	}
	status, body = call(http.MethodPut, "leads/"+winner+"/licences", crmports.ReplaceLeadLicencesRequest{
		Items: []crmports.LeadLicenceDto{{Number: "MP-20B-12345", Forms: []string{"20B"}, ValidTo: "2030-01-01", Active: true}},
	})
	if status != http.StatusOK && status != http.StatusNoContent {
		t.Fatalf("licences: %d %s", status, body)
	}
	status, body = call(http.MethodGet, "leads/"+winner+"/licences", nil)
	if status != http.StatusOK || len(hosttest.DecodeInto[crmports.LeadLicencesResponse](t, body).Items) != 1 {
		t.Fatalf("read licences: %d %s", status, body)
	}

	status, body = call(http.MethodPost, "leads/"+winner+"/merge", crmports.MergeLeadRequest{LoserID: loser})
	if status != http.StatusOK && status != http.StatusNoContent {
		t.Fatalf("merge: %d %s", status, body)
	}
	status, body = call(http.MethodGet, "leads/"+loser, nil)
	if got := hosttest.DecodeInto[crmports.LeadDto](t, body); status != http.StatusOK || got.Stage != "merged" || got.MergedIntoID != winner {
		t.Fatalf("loser: %d %s", status, body)
	}
	status, body = call(http.MethodGet, "leads?limit=50", nil)
	if got := hosttest.DecodeInto[crmports.ListLeadsResponse](t, body); status != http.StatusOK || len(got.Items) != 1 {
		t.Fatalf("list keeps the merged lead: %d %s", status, body)
	}
	status, body = call(http.MethodGet, "leads/"+winner+"/history", nil)
	if got := hosttest.DecodeInto[crmports.ListLeadHistoryResponse](t, body); status != http.StatusOK || len(got.Events) < 3 {
		t.Fatalf("history misses the loser's writes: %d %s", status, body)
	}
	status, body = call(http.MethodPost, "leads/"+winner+"/undo-convert", nil)
	if status != http.StatusConflict {
		t.Fatalf("undo of an unconverted lead: %d %s", status, body)
	}
}
