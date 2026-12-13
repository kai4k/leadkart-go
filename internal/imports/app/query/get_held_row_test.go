package query_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

func TestGetHeldRow_AnswersVersionAndOpen(t *testing.T) {
	t.Parallel()
	rows := seededInbox(t)
	h := query.NewGetHeldRowHandler(rows)

	v, err := h.Handle(t.Context(), query.GetHeldRowQuery{TenantID: inboxTenant, RowID: p9})
	require.NoError(t, err)
	require.Equal(t, bulkimport.HeldRowView{RowID: uuid.MustParse(p9.String()), ImportID: uuid.MustParse(inboxImport),
		Kind: bulkimport.KindProducts, SourceKey: "P9", Payload: v.Payload, Version: 0, Open: true}, v)
	require.JSONEq(t, `{"source_key":"P9"}`, string(v.Payload))

	require.NoError(t, rows.UpdateByID(t.Context(), inboxTenant, p9, func(r *inbox.Row) (bool, error) {
		return true, r.Dismiss("duplicate", importlog.Actor{MembershipID: membership.ID(uuid.NewString())}, inboxAt)
	}))
	v, err = h.Handle(t.Context(), query.GetHeldRowQuery{TenantID: inboxTenant, RowID: p9})
	require.NoError(t, err)
	require.False(t, v.Open, "a dismissed row is closed")
	require.Equal(t, int64(1), v.Version)
}

func TestGetHeldRow_AnotherCompanysRowIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetHeldRowHandler(seededInbox(t))
	_, err := h.Handle(t.Context(), query.GetHeldRowQuery{TenantID: "0190a000-0000-7000-8000-00000000ffff", RowID: p9})
	require.ErrorIs(t, err, query.ErrInboxRowNotFound)
	require.ErrorIs(t, err, bulkimport.ErrHeldRowNotFound, "the kernel's read answers not-found only for a row the inbox does not hold")
}
