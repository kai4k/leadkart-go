//go:build integration

package hosttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

var SupplyMobileSeq atomic.Int64

const ContactsPath = "/api/v1/platform/unverified-contacts"

func SupplyForm(name string) platformports.CreateUnverifiedContactRequest {
	return platformports.CreateUnverifiedContactRequest{
		ContactName: name, MobileE164: fmt.Sprintf("+9197654%05d", SupplyMobileSeq.Add(1)), Email: "supply@pharmacy.test", Pincode: "411001", City: "Pune",
		District: "Pune", State: "Maharashtra", Street: "12 Mill Road", HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic",
		ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
}

func (f PlatformHTTP) CreateContact(t *testing.T, op string, req platformports.CreateUnverifiedContactRequest) platformports.CreateUnverifiedContactResponse {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodPost, ContactsPath, op, req)
	var out platformports.CreateUnverifiedContactResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("create contact: %d %s", r.Status, r.Body)
	}
	return out
}

func (f PlatformHTTP) ContactDetail(t *testing.T, op, id string) platformports.ContactDetailDto {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodGet, ContactsPath+"/"+id, op, nil)
	var d platformports.ContactDetailDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
		t.Fatalf("contact detail: %d %s", r.Status, r.Body)
	}
	return d
}

// verifiedContact has staff create, call and verify a contact; it answers the contact's id and its lead's.
func (f PlatformHTTP) VerifiedContact(t *testing.T, op string, req platformports.CreateUnverifiedContactRequest) (contactID, leadID string) {
	t.Helper()
	contactID = f.CreateContact(t, op, req).ID
	if c := f.Id.AuthedJSON(t, http.MethodPost, ContactsPath+"/"+contactID+"/calls", op, platformports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "rang out"}); c.Status != http.StatusCreated {
		t.Fatalf("log call: %d %s", c.Status, c.Body)
	}
	f.StartPublishStep(t)
	return contactID, f.VerifyAndAwaitLead(t, op, contactID)
}

func JsonHasCode(body []byte, code string) bool {
	var p struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &p) == nil && p.Error == code
}

func JsonHasField(body []byte, field string) bool {
	var p struct {
		Errors map[string][]string `json:"errors"`
	}
	return json.Unmarshal(body, &p) == nil && len(p.Errors[field]) > 0
}

// contactIDOfLead finds the contact a lead came from: the list shows the lead id on the contact's detail.
func (f PlatformHTTP) ContactIDOfLead(t *testing.T, op, leadID string) string {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodGet, ContactsPath+"?state=verified&page_size=100", op, nil)
	var l platformports.ListUnverifiedContactsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &l) != nil {
		t.Fatalf("list verified: %d %s", r.Status, r.Body)
	}
	for _, it := range l.Items {
		if d := f.ContactDetail(t, op, it.ID); d.PlatformLeadID != nil && *d.PlatformLeadID == leadID {
			return it.ID
		}
	}
	t.Fatalf("no verified contact holds lead %s", leadID)
	return ""
}

func CountEvents(t *testing.T, f PlatformHTTP, topic string) int {
	t.Helper()
	n := 0
	for _, et := range messagingtest.EventTypes(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) {
		if et == topic {
			n++
		}
	}
	return n
}

// mintPlatformTokenNoSupply is a platform token that holds a marketplace permission but not the supply console's.
func (f PlatformHTTP) MintPlatformTokenNoSupply(t *testing.T) string {
	t.Helper()
	return f.Id.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse}, false)
}
