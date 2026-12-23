//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

type approvalsWorld struct {
	F                         HTTPFixture
	Owner                     RegisteredTenant
	RepTok, LeadTok, OtherTok string
	Rep, Lead                 CreatedMember
	Customer, Product, Quotes string
}

func NewApprovalsWorld(t *testing.T) approvalsWorld {
	t.Helper()
	return NewApprovalsWorldOn(t, NewHTTPFixtureAt(t, time.Now))
}

// newApprovalsWorldOn builds the same company and people on a fixture the test chose.
func NewApprovalsWorldOn(t *testing.T, f HTTPFixture) approvalsWorld {
	t.Helper()
	owner := f.RegisterAndLogin(t, "approvals")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	lead := f.CreateMember(t, owner, "lead")
	f.AssignRole(t, owner.AccessToken, lead.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	other := f.CreateMember(t, owner, "other")
	f.AssignRole(t, owner.AccessToken, other.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	f.SetManager(t, owner.AccessToken, rep.MembershipID, lead.MembershipID)
	return approvalsWorld{
		F: f, Owner: owner, Rep: rep, Lead: lead,
		RepTok:   f.LoginToken(t, rep.Email, rep.Password),
		LeadTok:  f.LoginToken(t, lead.Email, lead.Password),
		OtherTok: f.LoginToken(t, other.Email, other.Password),
		Customer: f.SeedLeadAssignedTo(t, owner.TenantID, rep.MembershipID),
		Product:  f.seedPricedProduct(t, owner.TenantID, 10000, 9000),
		Quotes:   "/api/v1/orders/quotations",
	}
}

func (w approvalsWorld) Quote(t *testing.T, discountBps int32) string {
	t.Helper()
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.RepTok, ordersports.CreateQuotationRequest{
		CustomerLeadID: w.Customer, Items: []ordersports.QuotationLineRequest{{ProductID: w.Product, Quantity: 2, DiscountBps: discountBps}},
	})
	var c ordersports.CreateQuotationResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.Status, r.Body)
	}
	return c.QuotationID
}

func (w approvalsWorld) GetQuote(t *testing.T, tok, id string) ordersports.QuotationDto {
	t.Helper()
	r := w.F.AuthedJSON(t, http.MethodGet, w.Quotes+"/"+id, tok, nil)
	var q ordersports.QuotationDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &q) != nil {
		t.Fatalf("get quotation: %d %s", r.Status, r.Body)
	}
	return q
}

func WantCode(t *testing.T, what string, r HttpResp, status int, code string) {
	t.Helper()
	if r.Status != status || (code != "" && DecodeErrorCode(t, r.Body) != code) {
		t.Fatalf("%s: %d %s, want %d %s", what, r.Status, r.Body, status, code)
	}
}
