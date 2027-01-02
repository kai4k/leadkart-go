package ports_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder/purchaseordertest"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/stretchr/testify/require"
)

// An edit replaces the draft whole, so it names the version it was typed over.
func TestPatchOrder_NamesTheVersionItEdits(t *testing.T) {
	t.Parallel()
	orders := purchaseordertest.NewFakeRepository()
	id := purchaseorder.ID(uuid.NewString())
	orders.Orders[id] = purchaseorder.UnmarshalFromDB(purchaseorder.Snapshot{ID: id, TenantID: creditTenant, State: purchaseorder.StateDraft, Version: 3})
	now := func() time.Time { return creditNow }
	a := app.Application{Now: now, Commands: app.Commands{ChangePurchaseOrder: command.NewChangePurchaseOrderHandler(passThrough{}, orders, nil, nil, nil, nil, now)}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a,
		permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Orders.Manage}}, stubStampValidator{}, testExporter(), noAsks{})
	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/purchase/orders/"+id.String(), strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := patch(`{"supplier_id":"` + uuid.NewString() + `","lines":[]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	rec = patch(`{"supplier_id":"` + uuid.NewString() + `","lines":[],"expected_version":2}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "order_changed")
}
