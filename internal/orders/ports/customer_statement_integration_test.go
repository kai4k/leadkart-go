//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
// arch-test:no-synctest — real sockets and a real database
package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The closing balance of a statement ending today is the customer's dues figure, after every kind of money movement,
// and each line carries the balance before it plus its debit less its credit.
func TestHTTP_CustomerStatementClosesOnTheDues(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "statement")
	tok := owner.AccessToken

	read := func(path, token string, into any) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, path, token, nil)
		f.WantStatus(t, path, r, http.StatusOK)
		require.NoError(t, json.Unmarshal(r.Body, into))
	}
	orderPath := hosttest.OrdersInvoicedOrder(t, f, tok) // 106200 billed, 25000 paid as its token
	var order ordersports.OrderDto
	read(orderPath, tok, &order)
	lead := order.CustomerLeadID
	postOpeningBill(t, f, owner, lead, 3000)
	wrote := f.AuthedJSON(t, http.MethodPost, orderPath+"/write-offs", tok, ordersports.PostWriteOffRequest{AmountPaise: 200, Reason: "short paid by the customer"})
	f.WantStatus(t, "write off", wrote, http.StatusCreated)
	receipt := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{
		CustomerLeadID: lead, AmountPaise: 50000, Method: "upi", Reference: "UTR1",
		Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: order.InvoiceID, AmountPaise: 30000}},
	})
	refunded := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+receipt+"/refunds", tok,
		ordersports.RefundAdvanceRequest{AmountPaise: 4000, Method: "upi", Reference: "UTR2", RefundedOn: hosttest.BusinessToday()})
	f.WantStatus(t, "refund", refunded, http.StatusCreated)
	// A cheque not cleared yet is not money: neither the statement nor the dues counts it.
	held := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", tok, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "000123", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: 7000, ChequeDate: hosttest.BusinessToday(), ReceivedOn: hosttest.BusinessToday(),
	})
	f.WantStatus(t, "cheque", held, http.StatusCreated)

	path := "/api/v1/orders/customers/" + lead + "/statements"
	var st ordersports.CustomerStatementDto
	read(path, tok, &st)
	var accounts ordersports.ListCustomerAccountsResponse
	read("/api/v1/orders/customer-accounts", tok, &accounts)
	require.Len(t, accounts.Items, 1)
	assert.Equal(t, accounts.Items[0].OutstandingPaise, st.ClosingBalancePaise, "entries: %+v", st.Entries)

	balance := st.OpeningBalancePaise
	for _, e := range st.Entries {
		balance += e.DebitPaise - e.CreditPaise
		assert.Equal(t, balance, e.BalancePaise, "%s %s", e.Kind, e.Number)
	}
	assert.Equal(t, balance, st.ClosingBalancePaise)

	// A period before anything happened is empty and owes nothing.
	var old ordersports.CustomerStatementDto
	read(path+"?from=2025-04-01&to=2025-05-01", tok, &old)
	assert.Empty(t, old.Entries)
	assert.Zero(t, old.ClosingBalancePaise)

	for _, query := range []string{"?from=2026-05-02&to=2026-05-01", "?from=2024-01-01&to=2025-06-01", "?from=yesterday"} {
		f.WantStatus(t, query, f.AuthedJSON(t, http.MethodGet, path+query, tok, nil), http.StatusUnprocessableEntity)
	}
	// Another company's caller is told there is no such customer.
	other := f.RegisterAndLogin(t, "statement-other")
	f.WantStatus(t, "another company", f.AuthedJSON(t, http.MethodGet, path, other.AccessToken, nil), http.StatusNotFound)

	// A rep reads the statements of their own leads only.
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, tok, rep.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.SalesExecutive))
	f.GrantOverrides(t, tok, rep.MembershipID, []string{permission.IdentityPermissions.Orders.Payments.Read}, nil)
	f.WantStatus(t, "another rep's customer", f.AuthedJSON(t, http.MethodGet, path, f.LoginToken(t, rep.Email, rep.Password), nil), http.StatusNotFound)
}
