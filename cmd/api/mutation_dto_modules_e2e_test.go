//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0074 over HTTP for the commerce modules: a write answers the SAME body the
// module's GET returns to that caller (orders, tasks, inventory), and a caller who
// may write but not read gets 204 while the write still commits. (CRM and
// Dispatch pin the same rule in their ports unit tests.)

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

func TestE2E_OrderWrites_AnswerTheGETBody(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "orderdto")
	tok := owner.AccessToken
	create := func() string {
		r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok,
			ordersports.CreateQuotationRequest{CustomerLeadID: f.leadFor(t, tok), Items: ordersSampleItems(t, f, tok)})
		var c ordersports.CreateQuotationResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create quotation: %d %s", r.status, r.body)
		}
		return c.QuotationID
	}
	q1, q2 := create(), create()
	f.wantSameAsGet(t, "revise quotation", f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q1+"/revise", tok,
		ordersports.ReviseQuotationRequest{Items: ordersSampleItems(t, f, tok), Note: "second look"}), "/api/v1/orders/quotations/"+q1, tok)
	// the list reads only the current revision of a revised quotation, and still shows revision 2
	_, quotes, body := listQuotations(t, f, tok, "", nil)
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
	f.wantSameAsGet(t, "reject quotation", f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q2+"/reject", tok,
		ordersports.RejectQuotationRequest{Reason: "price"}), "/api/v1/orders/quotations/"+q2, tok)

	ap := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q1+"/approve", tok, nil)
	var approved ordersports.ApproveQuotationResponse
	if ap.status != http.StatusOK || json.Unmarshal(ap.body, &approved) != nil {
		t.Fatalf("approve: %d %s", ap.status, ap.body)
	}
	path := "/api/v1/orders/orders/" + approved.OrderID
	payToken(t, f, tok, approved.OrderID, 25000) // a token is a receipt for the order (plan 2 Task 13)
	f.wantSameAsGet(t, "confirm", f.authedJSON(t, http.MethodPost, path+"/confirm", tok, nil), path, tok)

	// a receipt's write answers the receipt as its GET (plan 2 Task 13)
	o := readOrder(t, f, tok, approved.OrderID)
	receipt := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 5000, Method: "upi",
		ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly)})
	f.wantSameAsGet(t, "cancel receipt", f.authedJSON(t, http.MethodPost, receiptsPath+"/"+receipt+"/cancellations", tok,
		ordersports.CancelReceiptRequest{Reason: "entered twice"}), receiptsPath+"/"+receipt, tok)
}

func TestE2E_OrderWrites_WithoutReadPermission_Answer204(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "orderview")
	p := permission.IdentityPermissions.Orders
	// a Sales Manager holds read and manage; revoke read: manage alone must commit and answer no body.
	// The quotation is on the writer's own lead: a write outside the scope is a 404 (ADR 0076 W1).
	m, tok := f.writerWith(t, owner, "oview", []string{p.Quotations.Manage}, []string{p.Quotations.Read})
	r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken,
		ordersports.CreateQuotationRequest{CustomerLeadID: f.seedLeadAssignedTo(t, owner.TenantID, m.membershipID), Items: ordersSampleItems(t, f, owner.AccessToken)})
	var c ordersports.CreateQuotationResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.status, r.body)
	}
	rej := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+c.QuotationID+"/reject", tok,
		ordersports.RejectQuotationRequest{Reason: "price"})
	f.want204(t, "reject without quotations.read", rej)
	if got := jsonObject(t, f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+c.QuotationID, owner.AccessToken, nil))["state"]; got != "rejected" {
		t.Errorf("the 204 write did not commit: state = %v", got)
	}
}

func TestE2E_TaskWrites_AnswerTheGETBodyAnd204WithoutRead(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "taskdto")
	tok := owner.AccessToken
	create := func(token, assignee string) string {
		r := f.authedJSON(t, http.MethodPost, "/api/v1/tasks/work-items", token, tasksports.CreateWorkItemRequest{
			Type: "follow_up", Title: "Call the chemist", AssignedToMembershipID: assignee, DueAt: time.Now().Add(48 * time.Hour)})
		var c tasksports.CreateWorkItemResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create work item: %d %s", r.status, r.body)
		}
		return c.WorkItemID
	}
	a, b := create(tok, owner.MembershipID), create(tok, owner.MembershipID)
	pa, pb := "/api/v1/tasks/work-items/"+a, "/api/v1/tasks/work-items/"+b
	f.wantSameAsGet(t, "start", f.authedJSON(t, http.MethodPost, pa+"/start", tok, nil), pa, tok)
	f.wantSameAsGet(t, "complete", f.authedJSON(t, http.MethodPost, pa+"/complete", tok, nil), pa, tok)
	f.wantSameAsGet(t, "cancel", f.authedJSON(t, http.MethodPost, pb+"/cancel", tok, tasksports.CancelWorkItemRequest{Reason: "no longer needed"}), pb, tok)

	p := permission.IdentityPermissions.Tasks.WorkItems
	m, mtok := f.writerWith(t, owner, "tview", []string{}, []string{p.Read})
	c := create(tok, m.membershipID)
	f.want204(t, "start without tasks.work_items.read", f.authedJSON(t, http.MethodPost, "/api/v1/tasks/work-items/"+c+"/start", mtok, nil))
	if got := jsonObject(t, f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items/"+c, tok, nil))["state"]; got != "in_progress" {
		t.Errorf("the 204 write did not commit: state = %v", got)
	}
}

func TestE2E_ProductWrites_AnswerTheGETBodyAnd204WithoutRead(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "invdto")
	tok := owner.AccessToken
	id := invCreateProduct(t, f, tok, "DTO-001", nil)
	path := "/api/v1/inventory/products/" + id
	name := "Renamed Tablet"
	f.wantSameAsGet(t, "update", f.authedJSON(t, http.MethodPatch, path, tok, invports.UpdateProductRequest{Name: &name}), path, tok)
	f.wantSameAsGet(t, "deactivate", f.authedJSON(t, http.MethodPost, path+"/deactivate", tok, nil), path, tok)
	f.wantSameAsGet(t, "reactivate", f.authedJSON(t, http.MethodPost, path+"/reactivate", tok, nil), path, tok)

	// the seeded Purchase Manager manages the catalogue and reads it (G3), so it gets the GET's body
	pm := f.createMember(t, owner, "purchase")
	f.assignRole(t, owner.AccessToken, pm.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.PurchaseManager))
	ptok := f.loginToken(t, pm.email, pm.password)
	renamedByPM := "Renamed By Purchase Manager"
	f.wantSameAsGet(t, "update by the Purchase Manager", f.authedJSON(t, http.MethodPatch, path, ptok, invports.UpdateProductRequest{Name: &renamedByPM}), path, ptok)

	// a caller who may manage the catalogue without reading it: 204, and it commits
	writer := f.createMember(t, owner, "catalogwriter")
	f.assignRole(t, owner.AccessToken, writer.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.OfficeExecutive))
	f.grantOverrides(t, owner.AccessToken, writer.membershipID, []string{permission.IdentityPermissions.Inventory.Catalog.Manage}, nil)
	wtok := f.loginToken(t, writer.email, writer.password)
	renamed := "Renamed By Writer"
	f.want204(t, "update without inventory.catalog.read", f.authedJSON(t, http.MethodPatch, path, wtok, invports.UpdateProductRequest{Name: &renamed}))
	if got := jsonObject(t, f.authedJSON(t, http.MethodGet, path, tok, nil))["name"]; got != renamed {
		t.Errorf("the 204 write did not commit: name = %v", got)
	}
}
