package ports

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
)

type directTx struct{}

func (directTx) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
	return fn(ctx)
}

type freeMoney struct{}

func (freeMoney) LockMoney(context.Context, tenancy.ID, string) error         { return nil }
func (freeMoney) LockMoneyOfMany(context.Context, tenancy.ID, []string) error { return nil }

// Cancelling an opening receivable typed wrong: a writer who may not read it gets 204 (ADR 0074), one money has
// moved on is refused, and a cancelled bill takes no number.
func TestOpeningReceivableHTTP_Cancel(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	openings := openingreceivabletest.NewFakeRepository()
	now := func() time.Time { return time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC) }
	post := func() openingreceivable.ID {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: uuid.NewString(), Kind: openingreceivable.KindBill,
			BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), OpenPaise: 40000, ImportID: uuid.NewString(),
			Actor: memberid.ID(uuid.NewString()), Now: now(),
		})
		require.NoError(t, err)
		require.NoError(t, openings.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{o}))
		return o.ID()
	}
	a := app.Application{Commands: app.Commands{
		CancelOpeningReceivable:     command.NewCancelOpeningReceivableHandler(directTx{}, freeMoney{}, openings, now),
		FillOpeningReceivableNumber: command.NewFillOpeningReceivableNumberHandler(openings),
	}}
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid.String(), TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Orders.Customers.Import}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tid)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	send := func(h http.Handler, method, id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, "/", strings.NewReader(body))
		req.SetPathValue("openingReceivableId", id)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	cancel := handleCancelOpeningReceivable(log, a)

	wrong := post()
	rec := send(cancel, http.MethodPost, wrong.String(), `{"reason":"wrong amount"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	got, err := openings.GetByID(t.Context(), tid, wrong)
	require.NoError(t, err)
	require.Equal(t, "wrong amount", got.CancelReason())

	rec = send(handleFillOpeningReceivable(log, a), http.MethodPatch, wrong.String(), `{"bill_number":"INV-1"}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), errCodeOpeningReceivableCancelled)

	used := post()
	openings.Moved = map[openingreceivable.ID]int64{used: 100}
	rec = send(cancel, http.MethodPost, used.String(), `{"reason":"wrong amount"}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), errCodeOpeningReceivableSettled)

	rec = send(cancel, http.MethodPost, post().String(), `{"reason":" "}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	rec = send(cancel, http.MethodPost, uuid.NewString(), `{"reason":"wrong"}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}
