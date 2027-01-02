//go:build integration

// arch-test:no-timeout-needed — every request and router runs on t.Context().

package service_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A deposit recorded by mistake is undone over HTTP, and the cheque keeps the record of it.
func TestComponent_AWrongChequeDepositIsUndone(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	owner := s.token(uuid.NewString(), 0)

	var recorded ordersports.ChequeDto
	s.call(t, owner, http.MethodPost, "/api/v1/orders/cheques", ordersports.RecordChequeRequest{
		CustomerLeadID: s.lead, Number: "123456", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: 10000, ChequeDate: today(),
	}, http.StatusCreated, &recorded)
	path := "/api/v1/orders/cheques/" + recorded.ID
	s.call(t, owner, http.MethodPost, path+"/deposits", ordersports.ChequeDayRequest{}, http.StatusOK, nil)

	reason := ordersports.UndoChequeStepRequest{Reason: "deposit keyed on the wrong cheque"}
	s.call(t, owner, http.MethodPost, path+"/clearance-reversals", reason, http.StatusConflict, nil)
	s.call(t, owner, http.MethodPost, path+"/settlement-reversals", reason, http.StatusConflict, nil)
	s.call(t, owner, http.MethodPost, path+"/deposit-reversals", ordersports.UndoChequeStepRequest{Reason: "no"}, http.StatusUnprocessableEntity, nil)

	var back ordersports.ChequeDto
	s.call(t, owner, http.MethodPost, path+"/deposit-reversals", reason, http.StatusOK, &back)
	require.Equal(t, "in_hand", back.State)
	require.Len(t, back.Corrections, 1)
	require.Equal(t, "deposit", back.Corrections[0].Step)
	require.Equal(t, today(), back.Corrections[0].UndoneDate)
	require.Equal(t, reason.Reason, back.Corrections[0].Reason)
}
