//go:build integration

package hosttest

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identitydb "github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// seedLeadAssignedTo inserts a CRM lead assigned to membershipID and returns its id. It is a customer
// the company can quote: the lead's state is recorded (Karnataka, 29) and the company has a GSTIN
// ([httpFixture.gstRegister]), the two facts a sale's GST needs (GOR-I1, GOR-I2); the lead's address
// and pincode let its goods be dispatched (workbook importer Task 4).
func (f HTTPFixture) SeedLeadAssignedTo(t *testing.T, tenantID, membershipID string) string {
	t.Helper()
	f.GstRegister(t, tenantID)
	id := uuid.NewString()
	crmtest.SeedLeads(t.Context(), t, f.Pool, crmtest.Lead{
		ID: id, TenantID: tenantID, Name: "Scope Lead", Phone: UniquePhone(), StateCode: "29",
		Assignee: membershipID, AssignedAt: time.Now(), AddressLine1: "12 MG Road", Pincode: "560001",
	})
	return id
}

// httpGSTIN is the GSTIN the fixtures give a company that sells: registered in Karnataka (29).
const httpGSTIN = "29ABCPE1234F1Z5"

// gstRegister records [httpGSTIN] on the company when it has no GSTIN: a company charges GST, and so
// quotes, only with one (GOR-I2). It also records the company's address in Karnataka when it has none:
// an invoice needs the company's state (workbook importer Task 4). A fixture shortcut on the company row;
// the statutory and profile routes have their own tests. A company that already has a GSTIN or an
// address keeps it. It records a drug licence too: an invoice is refused without one in force.
func (f HTTPFixture) GstRegister(t *testing.T, tenantID string) {
	t.Helper()
	identitytest.EditTenant(t.Context(), t, f.Pool, tenancy.ID(tenantID), func(p *identitydb.UpdateTenantParams) {
		if p.GstNumber == "" {
			p.GstNumber = httpGSTIN
		}
		if p.AdminAddressStreet == "" && p.AdminAddressCity == "" && p.AdminAddressPincode == "" {
			p.AdminAddressStreet, p.AdminAddressCity, p.AdminAddressDistrict = "12 MG Road", "Bengaluru", "Bengaluru Urban"
			p.AdminAddressState, p.AdminAddressStateCode, p.AdminAddressPincode = "Karnataka", "KA", "560001"
		}
	})
	l, err := companylicence.New(companylicence.ID(uuid.NewString()), tenancy.ID(tenantID), companylicence.Fields{
		Forms: []string{"20B", "21B"}, Number: "KA-B1-FIXTURE", IssuingStateCode: "29", ValidFrom: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
	}, companylicence.Author{OperatorPersonID: uuid.NewString()}, time.Now())
	require.NoError(t, err)
	err = identityadapters.NewCompanyLicenceRepository(pg.NewTransactor(f.Pool)).Add(t.Context(), l)
	if !errors.Is(err, companylicence.ErrDuplicate) {
		require.NoError(t, err)
	}
}

// leadFor seeds a lead in the company the token belongs to (read from the token's own tenant claim)
// and returns its id: quotation create answers 404 lead_not_found for a lead that does not exist,
// whatever the caller's scope (review G4 M-1), so a flow that quotes needs a real customer.
func (f HTTPFixture) LeadFor(t *testing.T, tok string) string {
	t.Helper()
	return f.SeedLeadAssignedTo(t, TenantOfToken(t, tok), uuid.NewString())
}

// tenantOfToken is the company a token belongs to (its own tenant claim).
func TenantOfToken(t *testing.T, tok string) string {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", tok)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("token payload: %v", err)
	}
	var claims struct {
		TenantID string `json:"tenant_id"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.TenantID == "" {
		t.Fatalf("token tenant claim: %v (%s)", err, payload)
	}
	return claims.TenantID
}

// quoteAndOrder has the owner quote lead and approve it; it returns both ids.
func (f HTTPFixture) QuoteAndOrder(t *testing.T, ownerTok, lead string) (quotationID, orderID string) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", ownerTok,
		ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: OrdersSampleItems(t, f, ownerTok)})
	var c ordersports.CreateQuotationResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.Status, r.Body)
	}
	a := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+c.QuotationID+"/approve", ownerTok, nil)
	var ap ordersports.ApproveQuotationResponse
	if a.Status != http.StatusOK || json.Unmarshal(a.Body, &ap) != nil {
		t.Fatalf("approve: %d %s", a.Status, a.Body)
	}
	time.Sleep(5 * time.Millisecond) // arch-test:wait-justified — distinct created_at keeps list order deterministic
	return c.QuotationID, ap.OrderID
}

func IdsOf[T any](items []T, id func(T) string) []string { // arch-test:bare-any-generic — projection helper
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, id(it))
	}
	slices.Sort(out)
	return out
}
