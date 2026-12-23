//go:build integration

package hosttest

import (
	"testing"

	"github.com/google/uuid"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func (o TokenOrder) ReceiptRequest(t *testing.T, amount int64) ordersports.RecordReceiptRequest {
	t.Helper()
	return ordersports.RecordReceiptRequest{
		CustomerLeadID: o.Lead, AmountPaise: amount, Method: "upi", Reference: "UTR-" + uuid.NewString(),
		ReceivedOn: BusinessToday(), OrderID: o.OrderID,
	}
}
