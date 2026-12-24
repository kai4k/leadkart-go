package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

func TestGetLeadWallet_NoAccountIsPaidAndBlocked(t *testing.T) {
	t.Parallel()
	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Wallet.Read})
	a, _, _ := buildApp(t)
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/lead-wallet", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out ports.LeadWalletResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Mode != "paid" || out.BalancePaisa != 0 || out.Block == nil || *out.Block != leadaccount.CodePaidModeUnavailable {
		t.Errorf("wallet = %+v, want paid, 0 paisa, blocked paid_mode_unavailable", out)
	}
}

func TestGetLeadWallet_ComplimentaryShowsAllowance(t *testing.T) {
	t.Parallel()
	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Wallet.Read})
	a, _, accounts := buildApp(t)
	n := 5
	leadaccounttest.SeedComplimentary(t, accounts, leadaccount.TenantID(claims.TenantID), &n, time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/lead-wallet", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out ports.LeadWalletResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Mode != "complimentary" || out.AllowanceTotal == nil || *out.AllowanceTotal != 5 ||
		out.AllowanceLeft == nil || *out.AllowanceLeft != 5 || out.Block != nil {
		t.Errorf("wallet = %+v, want complimentary with 5 of 5 left and no block", out)
	}
}

func TestGetLeadWallet_NeedsWalletRead(t *testing.T) {
	t.Parallel()
	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Leads.Browse})
	a, _, _ := buildApp(t)
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/lead-wallet", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", rec.Code)
	}
}

// A declined request is never part of the statement, so it cannot be asked for.
func TestGetLeadWalletEntries_RefusesTheDeclinedKind(t *testing.T) {
	t.Parallel()
	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Wallet.Read})
	for _, s := range ports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			t.Fatal(err)
		}
	}
	a, _, _ := buildApp(t)
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/lead-wallet/entries?kind=declined", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d %s, want 400", rec.Code, rec.Body.String())
	}
}
