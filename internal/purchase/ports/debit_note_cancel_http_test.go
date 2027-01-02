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

// Cancelling an issued debit note answers it as its GET, cancelled and holding no credit; a second cancel is refused.
func TestPurchaseHTTP_CancelAnswersTheDebitNote(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Bills.Read, pu.Bills.Manage)
	path := "/api/v1/purchase/debit-notes/" + r.shortNote(t, 4000).String()

	rec := r.send(t, http.MethodPost, path+"/cancellations", ports.ReasonRequest{Reason: "wrong supplier"})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, r.send(t, http.MethodGet, path, nil).Body.String(), rec.Body.String())
	var dto ports.DebitNoteDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto))
	require.Equal(t, "cancelled", dto.Status)
	require.NotNil(t, dto.CancelledAt)
	require.Equal(t, "wrong supplier", dto.CancelReason)
	require.Zero(t, dto.UnappliedPaise)

	again := r.send(t, http.MethodPost, path+"/cancellations", ports.ReasonRequest{Reason: "wrong supplier"})
	require.Equal(t, http.StatusConflict, again.Code, again.Body.String())
	require.Equal(t, "debit_note_cancelled", refusalOf(t, again).Error)
}

// Cancelling takes the permission that issues a debit note, not the one that reads it.
func TestPurchaseHTTP_CancelDebitNoteNeedsBillsManage(t *testing.T) {
	t.Parallel()
	r := newCreditRig(t, permission.IdentityPermissions.Purchase.Bills.Read)
	rec := r.send(t, http.MethodPost, "/api/v1/purchase/debit-notes/"+uuid.NewString()+"/cancellations", map[string]any{})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}
