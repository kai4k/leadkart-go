//go:build integration

package hosttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

const ReceiptsPath = "/api/v1/orders/receipts"

// tokenSagaPools are the pools a running test stack carries the token saga on (startFulfilmentStackWith records them):
// payToken starts the order event stack only on a pool none runs on, never a second consumer of the same events.
var tokenSagaPools sync.Map

// readOrder is GET /orders/orders/{orderId} as the caller sees it.
func ReadOrder(t *testing.T, f HTTPFixture, tok, orderID string) ordersports.OrderDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, tok, nil)
	var dto ordersports.OrderDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
		t.Fatalf("read the order: %d %s", r.Status, r.Body)
	}
	return dto
}

// payToken records the token of the order (quotation_approved) on the receipts route, a receipt for the order dated the
// day the order was made, and waits until the order takes it (token_paid) and the money side holds it: money received
// by hand is a receipt since the hand token route retired. The token saga runs on the pool's stack: the order event stack is
// started when no stack on the pool carries it.
// It returns the receipt's id.
func PayToken(t *testing.T, f HTTPFixture, tok, orderID string, amount int64) string {
	t.Helper()
	if _, running := tokenSagaPools.Load(f.Pool); !running {
		StartOrderEventStack(t, f.Pool)
	}
	o := ReadOrder(t, f, tok, orderID)
	r := f.AuthedJSON(t, http.MethodPost, ReceiptsPath, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: amount,
		Method: "upi", Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: orderID})
	var created ordersports.CreatedNumberResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("record the token receipt: %d %s", r.Status, r.Body)
	}
	WaitFor(t, "the order takes the receipt as its token and the money side holds it", func() bool {
		dto := ReadOrder(t, f, tok, orderID)
		return dto.State == "token_paid" && dto.Token != nil && dto.Token.Earmark == "held"
	})
	return created.ID
}

// clearedChequeOn records a cheque of the customer lead for paise allocated to the order (dated yesterday), deposits and
// clears it on its routes: its clearance writes the order's full payment, the only money received a payment is since the
// hand full payment retired (plan 2 Task 13).
func ClearedChequeOn(t *testing.T, f HTTPFixture, tok, lead, orderID string, paise int64) {
	t.Helper()
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", tok, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: fmt.Sprintf("%06d", uuid.New().ID()%1_000_000), DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: paise, ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: paise}},
	})
	var chq ordersports.ChequeDto
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &chq) != nil {
		t.Fatalf("record the cheque: %d %s", r.Status, r.Body)
	}
	base := "/api/v1/orders/cheques/" + chq.ID
	for _, step := range []string{"/deposits", "/clearances"} {
		if d := f.AuthedJSON(t, http.MethodPost, base+step, tok, nil); d.Status != http.StatusOK {
			t.Fatalf("cheque %s: %d %s", step, d.Status, d.Body)
		}
	}
}
