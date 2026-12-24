//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// Every batch read (one, a medicine's list, the register, FEFO) leaves the purchase price out for
// stock staff who do not read purchase bills.
func TestHTTP_Inventory_PurchasePriceNeedsPurchaseBillsRead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "invprice")
	tok := owner.AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "PRICE-1", nil)
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, tok, p, "PRICED", expiry.MonthEnd(now.Year(), now.Month()+12), map[string]any{"initial_quantity": 10})
	if add.Status != http.StatusCreated {
		t.Fatalf("add: %d %s", add.Status, add.Body)
	}
	id, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	m := f.CreateMember(t, owner, "dispatcher")
	f.AssignRole(t, tok, m.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.DispatchManager))
	// No seeded role writes stock without reading bills, so grant it alone.
	f.GrantOverrides(t, tok, m.MembershipID, []string{permission.IdentityPermissions.Inventory.Stock.Manage}, nil)
	dispatcher := f.LoginToken(t, m.Email, m.Password)

	for _, path := range []string{"/batches/" + id, "/products/" + p + "/batches", "/batches", "/products/" + p + "/fefo-batches?quantity=1"} {
		for who, c := range map[string]struct {
			tok  string
			sees bool
		}{"owner": {tok, true}, "dispatcher": {dispatcher, false}} {
			r := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory"+path, c.tok, nil)
			if r.Status != http.StatusOK || !strings.Contains(string(r.Body), "PRICED") {
				t.Fatalf("%s %s: %d %s", who, path, r.Status, r.Body)
			}
			if strings.Contains(string(r.Body), "purchase_price_paise") != c.sees {
				t.Errorf("%s %s: purchase price present = %v, want %v: %s", who, path, !c.sees, c.sees, r.Body)
			}
		}
	}

	// A guess of the stored price is answered the same, right or wrong, to someone who may not read it.
	fill := func(tok string, paise int64) (int, string) {
		r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/batches/"+id, tok, map[string]any{"purchase_price_paise": paise})
		return r.Status, string(r.Body)
	}
	priced := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, tok, nil).Body)
	price, ok := priced["purchase_price_paise"].(float64)
	if !ok {
		t.Fatalf("no stored price: %v", priced)
	}
	rightStatus, right := fill(dispatcher, int64(price))
	wrongStatus, wrong := fill(dispatcher, int64(price)+1)
	if rightStatus != http.StatusUnprocessableEntity || rightStatus != wrongStatus || right != wrong {
		t.Errorf("right guess %d %s, wrong guess %d %s: want one identical 422", rightStatus, right, wrongStatus, wrong)
	}
	if status, body := fill(tok, int64(price)); status != http.StatusOK {
		t.Errorf("owner repeats the price: %d %s", status, body)
	}

	// Stock value is quantity times price, so its order is refused too.
	for tok, want := range map[string]int{tok: http.StatusOK, dispatcher: http.StatusForbidden} {
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products?sort=stock_value:desc", tok, nil); r.Status != want {
			t.Errorf("stock_value sort = %d, want %d: %s", r.Status, want, r.Body)
		}
	}
}
