package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// Cancelling an opening payable typed wrong answers it as its GET, owing nothing; one money has moved on is refused.
func TestPurchaseHTTP_CancelAnswersTheOpeningPayable(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Suppliers.Import, pu.Payments.Read, pu.Payments.Record)
	id := r.openingCredit(t, 4000)
	path := "/api/v1/purchase/opening-payables/" + id.String()

	rec := r.send(t, http.MethodPost, path+"/cancellations", ports.ReasonRequest{Reason: "wrong amount"})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, r.send(t, http.MethodGet, path, nil).Body.String(), rec.Body.String())
	var dto ports.OpeningPayableDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto))
	require.NotNil(t, dto.CancelledAt)
	require.Equal(t, "wrong amount", dto.CancelReason)
	require.Zero(t, dto.OutstandingPaise)

	used := r.openingCredit(t, 4000)
	applied := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: r.supplier,
		SourceKind: "opening", SourceID: used.String(), Applications: []ports.ApplicationLineDto{toBillLine(r.openBill(1000), 1000)}})
	require.Equal(t, http.StatusOK, applied.Code, applied.Body.String())
	refused := r.send(t, http.MethodPost, "/api/v1/purchase/opening-payables/"+used.String()+"/cancellations", ports.ReasonRequest{Reason: "wrong"})
	require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
	require.Equal(t, "opening_payable_settled", refusalOf(t, refused).Error)
}

// Cancelling takes the permission that imports the entry, not the one that records payments.
func TestPurchaseHTTP_CancelOpeningPayableNeedsSuppliersImport(t *testing.T) {
	t.Parallel()
	r := newCreditRig(t, permission.IdentityPermissions.Purchase.Payments.Record)
	rec := r.send(t, http.MethodPost, "/api/v1/purchase/opening-payables/"+uuid.NewString()+"/cancellations", map[string]any{})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}
