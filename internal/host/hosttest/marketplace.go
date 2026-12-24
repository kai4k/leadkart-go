//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// inCrmBuyer registers a company whose member browses, buys and keeps a CRM, with an allowance of three.
func (f PlatformHTTP) InCrmBuyer(t *testing.T, slug string) RegisteredTenant {
	t.Helper()
	b := f.Id.RegisterAndLogin(t, slug)
	b.AccessToken = f.MintBuyerTokenWith(t, b,
		permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Crm.Leads.Read, permission.IdentityPermissions.Crm.Leads.Manage)
	f.SeedAllowance(t, b.TenantID, 3)
	return b
}

// assigningBuyer is inCrmBuyer who may also hand a bought lead to a colleague: the CRM's assign permission over the whole company.
func (f PlatformHTTP) AssigningBuyer(t *testing.T, slug string) (b RegisteredTenant, rep, leaver CreatedMember) {
	t.Helper()
	b = f.Id.RegisterAndLogin(t, slug)
	// with the admin sign-in, before it is traded for the buyer's narrower token
	rep = f.Id.CreateMember(t, b, "rep")
	leaver = f.Id.CreateMember(t, b, "leaver")
	if r := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", b.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("mark the leaver: %d %s", r.Status, r.Body)
	}
	b.AccessToken = f.MintBuyerTokenWith(t, b,
		permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Crm.Leads.Read, permission.IdentityPermissions.Crm.Leads.Manage,
		permission.IdentityPermissions.Crm.Leads.Assign, permission.IdentityPermissions.Crm.Leads.ReadAll,
		permission.IdentityPermissions.Marketplace.Wallet.Read, permission.IdentityPermissions.Marketplace.Purchases.Read)
	f.SeedAllowance(t, b.TenantID, 3)
	return b, rep, leaver
}

func (f PlatformHTTP) Checkout(t *testing.T, b RegisteredTenant, body platformports.CheckoutBody, hdr map[string]string) (int, platformports.CheckoutResponse, []byte) {
	t.Helper()
	r := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/checkouts", b.AccessToken, body, hdr)
	var out platformports.CheckoutResponse
	if r.Status == http.StatusOK && json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("checkout answer: %s", r.Body)
	}
	return r.Status, out, r.Body
}
