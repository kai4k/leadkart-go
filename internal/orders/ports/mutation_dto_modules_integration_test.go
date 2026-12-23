//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0074 over HTTP for the commerce modules: a write answers the SAME body the
// module's GET returns to that caller (orders, tasks, inventory), and a caller who
// may write but not read gets 204 while the write still commits. (CRM and
// Dispatch pin the same rule in their ports unit tests.)

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

func TestHTTP_OrderWrites_AnswerTheGETBody(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "orderdto")
	tok := owner.AccessToken
	create := func() string {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok,
			ordersports.CreateQuotationRequest{CustomerLeadID: f.LeadFor(t, tok), Items: hosttest.OrdersSampleItems(t, f, tok)})
		var c ordersports.CreateQuotationResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create quotation: %d %s", r.Status, r.Body)
		}
		return c.QuotationID
	}
	q1, q2 := create(), create()
	f.WantSameAsGet(t, "revise quotation", f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q1+"/revise", tok,
		ordersports.ReviseQuotationRequest{Items: hosttest.OrdersSampleItems(t, f, tok), Note: "second look"}), "/api/v1/orders/quotations/"+q1, tok)
	// the list reads only the current revision of a revised quotation, and still shows revision 2
	_, quotes, body := hosttest.ListQuotations(t, f, tok, "", nil)
	listed := false
	for _, q := range quotes.Items {
		if q.ID == q1 {
			listed = true
			if q.RevisionNumber != 2 {
				t.Errorf("revised quotation listed at revision %d, want 2", q.RevisionNumber)
			}
		}
	}
	if !listed {
		t.Errorf("revised quotation missing from the list: %s", body)
	}
	f.WantSameAsGet(t, "reject quotation", f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q2+"/reject", tok,
		ordersports.RejectQuotationRequest{Reason: "price"}), "/api/v1/orders/quotations/"+q2, tok)

	ap := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q1+"/approve", tok, nil)
	var approved ordersports.ApproveQuotationResponse
	if ap.Status != http.StatusOK || json.Unmarshal(ap.Body, &approved) != nil {
		t.Fatalf("approve: %d %s", ap.Status, ap.Body)
	}
	path := "/api/v1/orders/orders/" + approved.OrderID
	hosttest.PayToken(t, f, tok, approved.OrderID, 25000) // a token is a receipt for the order (plan 2 Task 13)
	f.WantSameAsGet(t, "confirm", f.AuthedJSON(t, http.MethodPost, path+"/confirm", tok, nil), path, tok)

	// a receipt's write answers the receipt as its GET (plan 2 Task 13)
	o := hosttest.ReadOrder(t, f, tok, approved.OrderID)
	receipt := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 5000, Method: "upi",
		ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly)})
	f.WantSameAsGet(t, "cancel receipt", f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+receipt+"/cancellations", tok,
		ordersports.CancelReceiptRequest{Reason: "entered twice"}), hosttest.ReceiptsPath+"/"+receipt, tok)
}

func TestHTTP_OrderWrites_WithoutReadPermission_Answer204(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "orderview")
	p := permission.IdentityPermissions.Orders
	// a Sales Manager holds read and manage; revoke read: manage alone must commit and answer no body.
	// The quotation is on the writer's own lead: a write outside the scope is a 404 (ADR 0076 W1).
	m, tok := f.WriterWith(t, owner, "oview", []string{p.Quotations.Manage}, []string{p.Quotations.Read})
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken,
		ordersports.CreateQuotationRequest{CustomerLeadID: f.SeedLeadAssignedTo(t, owner.TenantID, m.MembershipID), Items: hosttest.OrdersSampleItems(t, f, owner.AccessToken)})
	var c ordersports.CreateQuotationResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.Status, r.Body)
	}
	rej := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+c.QuotationID+"/reject", tok,
		ordersports.RejectQuotationRequest{Reason: "price"})
	f.Want204(t, "reject without quotations.read", rej)
	if got := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+c.QuotationID, owner.AccessToken, nil))["state"]; got != "rejected" {
		t.Errorf("the 204 write did not commit: state = %v", got)
	}
}

func TestHTTP_TaskWrites_AnswerTheGETBodyAnd204WithoutRead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "taskdto")
	tok := owner.AccessToken
	create := func(token, assignee string) string {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tasks/work-items", token, tasksports.CreateWorkItemRequest{
			Type: "follow_up", Title: "Call the chemist", AssignedToMembershipID: assignee, DueAt: time.Now().Add(48 * time.Hour)})
		var c tasksports.CreateWorkItemResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create work item: %d %s", r.Status, r.Body)
		}
		return c.WorkItemID
	}
	a, b := create(tok, owner.MembershipID), create(tok, owner.MembershipID)
	pa, pb := "/api/v1/tasks/work-items/"+a, "/api/v1/tasks/work-items/"+b
	f.WantSameAsGet(t, "start", f.AuthedJSON(t, http.MethodPost, pa+"/start", tok, nil), pa, tok)
	f.WantSameAsGet(t, "complete", f.AuthedJSON(t, http.MethodPost, pa+"/complete", tok, nil), pa, tok)
	f.WantSameAsGet(t, "cancel", f.AuthedJSON(t, http.MethodPost, pb+"/cancel", tok, tasksports.CancelWorkItemRequest{Reason: "no longer needed"}), pb, tok)

	p := permission.IdentityPermissions.Tasks.WorkItems
	m, mtok := f.WriterWith(t, owner, "tview", []string{}, []string{p.Read})
	c := create(tok, m.MembershipID)
	f.Want204(t, "start without tasks.work_items.read", f.AuthedJSON(t, http.MethodPost, "/api/v1/tasks/work-items/"+c+"/start", mtok, nil))
	if got := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/tasks/work-items/"+c, tok, nil))["state"]; got != "in_progress" {
		t.Errorf("the 204 write did not commit: state = %v", got)
	}
}

func TestHTTP_ProductWrites_AnswerTheGETBodyAnd204WithoutRead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "invdto")
	tok := owner.AccessToken
	id := hosttest.InvCreateProduct(t, f, tok, "DTO-001", nil)
	path := "/api/v1/inventory/products/" + id
	name := "Renamed Tablet"
	f.WantSameAsGet(t, "update", f.AuthedJSON(t, http.MethodPatch, path, tok, invports.UpdateProductRequest{Name: &name}), path, tok)
	f.WantSameAsGet(t, "deactivate", f.AuthedJSON(t, http.MethodPost, path+"/deactivate", tok, nil), path, tok)
	f.WantSameAsGet(t, "reactivate", f.AuthedJSON(t, http.MethodPost, path+"/reactivate", tok, nil), path, tok)

	// the seeded Purchase Manager manages the catalogue and reads it (G3), so it gets the GET's body
	pm := f.CreateMember(t, owner, "purchase")
	f.AssignRole(t, owner.AccessToken, pm.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.PurchaseManager))
	ptok := f.LoginToken(t, pm.Email, pm.Password)
	renamedByPM := "Renamed By Purchase Manager"
	f.WantSameAsGet(t, "update by the Purchase Manager", f.AuthedJSON(t, http.MethodPatch, path, ptok, invports.UpdateProductRequest{Name: &renamedByPM}), path, ptok)

	// a caller who may manage the catalogue without reading it: 204, and it commits
	writer := f.CreateMember(t, owner, "catalogwriter")
	f.AssignRole(t, owner.AccessToken, writer.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.OfficeExecutive))
	f.GrantOverrides(t, owner.AccessToken, writer.MembershipID, []string{permission.IdentityPermissions.Inventory.Catalog.Manage}, nil)
	wtok := f.LoginToken(t, writer.Email, writer.Password)
	renamed := "Renamed By Writer"
	f.Want204(t, "update without inventory.catalog.read", f.AuthedJSON(t, http.MethodPatch, path, wtok, invports.UpdateProductRequest{Name: &renamed}))
	if got := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, path, tok, nil))["name"]; got != renamed {
		t.Errorf("the 204 write did not commit: name = %v", got)
	}
}
