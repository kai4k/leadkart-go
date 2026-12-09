package ports

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LB-3 and LB-4 at the HTTP boundary, on the shared single-lead world (one lead assigned to w.owner).

func (w *accessWorld) post(t *testing.T, c *jwt.Claims, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodPost, "/api/v1/crm/leads", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleCreateLead(silentLog(), w.app).ServeHTTP(rec, r)
	return rec
}

func (w *accessWorld) patch(t *testing.T, c *jwt.Claims, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodPatch, "/", strings.NewReader(body))
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleUpdateLead(silentLog(), w.app).ServeHTTP(rec, r)
	return rec
}

const newLeadBody = `{"contact_name":"Mahesh Agarwal","phone_e164":"+919876543210","city":"Indore","pincode":"452001","business_type":"PCD"}`

func TestCreateLead_AnswersCreatedWithTheNewId(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	rec := w.post(t, w.claims(w.other, permission.IdentityPermissions.Crm.Leads.Manage), newLeadBody)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var out struct{ ID string }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	l, err := w.leads.GetByID(t.Context(), tenant.ID(w.tenantID), crmlead.ID(out.ID))
	require.NoError(t, err)
	require.Equal(t, w.other, l.AssigneeMembershipID(), "assigned to the creator")
	require.Equal(t, "Indore", l.Profile().City)
}

func TestCreateLead_RefusalsCarryTheCodeTheWebShowsOnTheField(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body, code string
		status           int
	}{
		{"bad json", `{`, "invalid_body", 400},
		// RG2-M3: a field the route does not take is refused, as the PATCH refuses it, never dropped
		{"unknown field", `{"contact_name":"A","phone_e164":"+919876543210","pincode":"452001","email":"a@b.in"}`, "invalid_body", 400},
		{"assignee not a uuid", `{"contact_name":"A","phone_e164":"+919876543210","pincode":"452001","assignee_membership_id":"x"}`, "invalid_membership_id", 400},
		{"phone", `{"contact_name":"A","phone_e164":"98765","pincode":"452001"}`, "phone_invalid", 422},
		{"pincode missing", `{"contact_name":"A","phone_e164":"+919876543210"}`, "pincode_invalid", 422},
		{"name", `{"contact_name":" ","phone_e164":"+919876543210","pincode":"452001"}`, "contact_name_required", 422},
		{"business type", `{"contact_name":"A","phone_e164":"+919876543210","pincode":"452001","business_type":"Retail"}`, "business_type_invalid", 422},
		{"medicine system", `{"contact_name":"A","phone_e164":"+919876543210","pincode":"452001","medicine_system":"Unani"}`, "medicine_system_invalid", 422},
		{"name too long", `{"contact_name":"` + strings.Repeat("a", 201) + `","phone_e164":"+919876543210","pincode":"452001"}`, "contact_name_too_long", 422},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			rec := w.post(t, w.claims(w.other, permission.IdentityPermissions.Crm.Leads.Manage), tc.body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`)
		})
	}
}

func TestCreateLead_AssigneeOutsideTheCallersScopeIs422(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	// an own-scope caller may not hand a new lead to someone else (ADR 0076 W5), even holding assign
	body := `{"contact_name":"A","phone_e164":"+919876543210","pincode":"452001","assignee_membership_id":"` + w.owner + `"}`
	rec := w.post(t, w.claims(w.other, permission.IdentityPermissions.Crm.Leads.Manage, permission.IdentityPermissions.Crm.Leads.Assign), body)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"assignee_not_eligible"`)
}

// RG2-M5: handing the new lead to someone else is an assignment, so it needs crm.leads.assign like
// POST /assign; naming oneself needs nothing more than manage.
func TestCreateLead_AnotherAssigneeNeedsTheAssignPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	w := newAccessWorld(t)
	other := `{"contact_name":"A","phone_e164":"+919876543210","pincode":"452001","assignee_membership_id":"` + w.owner + `"}`
	rec := w.post(t, w.claims(w.other, p.Manage, p.ReadAll), other)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"error":"forbidden"`)
	require.Equal(t, http.StatusCreated, w.post(t, w.claims(w.other, p.Manage, p.ReadAll, p.Assign), other).Code, "with assign the same call is allowed")

	self := `{"contact_name":"B","phone_e164":"+919876543211","pincode":"452001","assignee_membership_id":"` + w.other + `"}`
	require.Equal(t, http.StatusCreated, w.post(t, w.claims(w.other, p.Manage), self).Code, "naming oneself is not an assignment to someone else")
}

func TestCreateLead_DuplicatePhoneNamesTheLeadOnlyToACallerWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	manage := permission.IdentityPermissions.Crm.Leads.Manage
	dupBody := `{"contact_name":"Copy","phone_e164":"+919812345678","pincode":"452001"}` // the world's lead holds this phone
	cases := []struct {
		name   string
		claims func(w *accessWorld) *jwt.Claims
		wantID bool
	}{
		{"the assignee sees it", func(w *accessWorld) *jwt.Claims { return w.claims(w.owner, manage) }, true},
		{"an all-scope reader sees it", func(w *accessWorld) *jwt.Claims {
			return w.claims(w.other, manage, permission.IdentityPermissions.Crm.Leads.ReadAll)
		}, true},
		{"a member outside its scope learns only that the number is taken", func(w *accessWorld) *jwt.Claims { return w.claims(w.other, manage) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			rec := w.post(t, tc.claims(w), dupBody)
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"error":"duplicate_phone"`)
			if tc.wantID {
				require.Contains(t, rec.Body.String(), `"existing_lead_id":"`+w.leadID+`"`)
			} else {
				require.NotContains(t, rec.Body.String(), "existing_lead_id")
			}
		})
	}
}

func TestUpdateLead_RefusalsAreFieldCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body, code string
		status           int
	}{
		{"nothing to change", `{}`, "invalid_body", 400},
		{"a field that is not editable here", `{"stage":"won"}`, "invalid_body", 400},
		{"phone", `{"phone_e164":"1"}`, "phone_invalid", 422},
		{"pincode", `{"pincode":"000000"}`, "pincode_invalid", 422},
		{"name", `{"contact_name":""}`, "contact_name_required", 422},
		{"gstin", `{"gstin":"27ABCDE1234F1Y5"}`, "gstin_invalid", 422},
		{"address", `{"address_line1":"` + strings.Repeat("a", 201) + `"}`, "address_line1_too_long", 422},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			rec := w.patch(t, w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.Manage), tc.body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`)
		})
	}
}

func TestUpdateLead_PhoneOfAnotherLeadIs409(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	manage := permission.IdentityPermissions.Crm.Leads.Manage
	// a second lead, created through the API by the other member, holds +919876543210
	require.Equal(t, http.StatusCreated, w.post(t, w.claims(w.other, manage), newLeadBody).Code)
	rec := w.patch(t, w.claims(w.owner, manage), `{"phone_e164":"+919876543210"}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"error":"duplicate_phone"`)
	require.NotContains(t, rec.Body.String(), "existing_lead_id", "the owner has no scope over the other member's lead")
}

func TestUpdateLead_TheCustomerColumnsAreEditable(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	rec := w.patch(t, w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.Manage),
		`{"gstin":"27abcde1234f1z5","address_line1":" Shop 4 ","address_line2":"MG Road","drug_licence_numbers":"20B-1, 21B-1","contact_person":"Ravi"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got LeadDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, []string{"27ABCDE1234F1Z5", "Shop 4", "MG Road", "20B-1, 21B-1", "Ravi"},
		[]string{got.GSTIN, got.AddressLine1, got.AddressLine2, got.DrugLicenceNumbers, got.ContactPerson})
}

// A lead never loses its phone, even while a phoneless imported customer exists: no phone is
// "taken" by a lead that has none.
func TestUpdateLead_ClearingThePhoneIsRefusedNotADuplicate(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	w.importedCustomer(t)
	rec := w.patch(t, w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.Manage), `{"phone_e164":""}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"error":"phone_invalid"`)
}
