package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

// A refused lead form answers 422 validation_failed with errors[field] = [code], and neither the message nor the body carries
// the value the caller sent. A create and an edit answer alike.
func TestLeadFormRefusal_NamesTheFieldByCodeAndEchoesNothing(t *testing.T) {
	t.Parallel()
	const secret = "ZZ-7731-secret"
	claims := platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})
	a, _, _ := buildApp(t)
	mux := wireMux(t, claims, a)
	valid := ports.CreateUnverifiedContactRequest{
		ContactName: "Acme Pharma", MobileE164: "+919876543210", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
	created := doRequest(t, mux, http.MethodPost, "/api/v1/platform/unverified-contacts", valid)
	var c ports.CreateUnverifiedContactResponse
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &c) != nil {
		t.Fatalf("seed: %d %s", created.Code, created.Body)
	}

	for _, tc := range []struct {
		name        string
		mut         func(*ports.CreateUnverifiedContactRequest)
		field, code string
	}{
		{"mobile", func(r *ports.CreateUnverifiedContactRequest) { r.MobileE164 = secret }, "mobile_e164", "invalid_format"},
		{"business type", func(r *ports.CreateUnverifiedContactRequest) { r.BusinessType = secret }, "business_type", "not_allowed"},
		{"gst", func(r *ports.CreateUnverifiedContactRequest) { r.HasGst, r.GstNumber = true, secret }, "gst_number", "invalid_format"},
		{"pan given, not declared", func(r *ports.CreateUnverifiedContactRequest) { r.PanNumber = "AABCU9603R" }, "pan_number", "mismatch"},
		{"city", func(r *ports.CreateUnverifiedContactRequest) { r.City = " " }, "city", "required"},
	} {
		for _, route := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/platform/unverified-contacts"},
			{http.MethodPatch, "/api/v1/platform/unverified-contacts/" + c.ContactID},
		} {
			t.Run(tc.name+" "+route.method, func(t *testing.T) {
				t.Parallel()
				req := valid
				tc.mut(&req)
				rec := doRequest(t, mux, route.method, route.path, req)
				var p struct {
					Error  string              `json:"error"`
					Errors map[string][]string `json:"errors"`
				}
				if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
					t.Fatalf("%d %s, want 422", rec.Code, rec.Body)
				}
				if p.Error != "validation_failed" || len(p.Errors[tc.field]) != 1 || p.Errors[tc.field][0] != tc.code {
					t.Errorf("answer %s, want validation_failed with errors[%s] = [%s]", rec.Body, tc.field, tc.code)
				}
				if strings.Contains(rec.Body.String(), secret) {
					t.Errorf("the answer echoes the caller's input: %s", rec.Body)
				}
			})
		}
	}
}
