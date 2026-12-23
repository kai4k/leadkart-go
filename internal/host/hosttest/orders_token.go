//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// tokenOrder is one company's order waiting for its token, read and paid through the http fixture.
type TokenOrder struct {
	F       HTTPFixture
	Owner   RegisteredTenant
	Lead    string
	OrderID string
	Path    string
}

func NewTokenOrder(t *testing.T, f HTTPFixture, name string) TokenOrder {
	t.Helper()
	owner := f.RegisterAndLogin(t, name)
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, lead)
	return TokenOrder{F: f, Owner: owner, Lead: lead, OrderID: orderID, Path: "/api/v1/orders/orders/" + orderID}
}

func (o TokenOrder) Read(t *testing.T) ordersports.OrderDto {
	t.Helper()
	var dto ordersports.OrderDto
	r := o.F.AuthedJSON(t, http.MethodGet, o.Path, o.Owner.AccessToken, nil)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
		t.Fatalf("read the order: %d %s", r.Status, r.Body)
	}
	return dto
}

func (o TokenOrder) Post(t *testing.T, what string, body any) {
	t.Helper()
	if r := o.F.AuthedJSON(t, http.MethodPost, o.Path+"/"+what, o.Owner.AccessToken, body); r.Status != http.StatusOK {
		t.Fatalf("%s: %d %s", what, r.Status, r.Body)
	}
}

// recordToken records a receipt of amount for the order through the command the receipts route will call (Task 13).
func (o TokenOrder) RecordToken(t *testing.T, amount int64) orderscommand.RecordReceiptResult {
	t.Helper()
	return o.RecordReceipt(t, amount, o.OrderID)
}

// recordReceipt records a receipt of amount from the order's customer, for orderID ("" = on account).
func (o TokenOrder) RecordReceipt(t *testing.T, amount int64, orderID string) orderscommand.RecordReceiptResult {
	t.Helper()
	pool, tx := o.F.Pool, pg.NewTransactor(o.F.Pool)
	record := orderscommand.NewRecordReceiptHandler(tx, ordersadapters.NewCustomerAccountRepository(pool, tx), ordersadapters.NewOrderRepository(pool, tx),
		ordersadapters.NewReceiptRepository(pool, tx), ordersadapters.NewCreditApplicationRepository(pool, tx), ordersadapters.NewCreditBalances(pool, tx),
		ordersadapters.NewDocumentNumberAllocator(pool), ordersadapters.NewPolicyReplicaRepository(pool, tx), time.Now,
		func() receipt.ID { return receipt.ID(ids.NewV7().String()) }, func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) })
	by := memberid.ID(o.Owner.MembershipID)
	res, err := record.Handle(tenancy.WithID(t.Context(), tenancy.ID(o.Owner.TenantID)), orderscommand.RecordReceiptCommand{
		TenantID: tenancy.ID(o.Owner.TenantID), By: by, Author: creditapplication.Author{MembershipID: by},
		CustomerLeadID: o.Lead, AmountPaise: amount, Method: "upi", Reference: "UTR-" + uuid.NewString()[:8], OrderID: orderID,
	})
	if err != nil {
		t.Fatalf("record the receipt: %v", err)
	}
	return res
}
