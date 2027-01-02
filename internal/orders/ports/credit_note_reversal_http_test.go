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
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type unusedLeads struct{ query.LeadSource }

type noEvents struct{}

func (noEvents) EnqueueInTx(context.Context, ...integrationevents.Event) error { return nil }

// A note on an opening bill is taken back by a SuperAdmin alone, once; the answer names the debit note.
func TestCreditNoteReversalHTTP_OpeningBillNoteNeedsASuperAdmin(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	now := func() time.Time { return time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC) }
	openings, notes, invoices := openingreceivabletest.NewFakeRepository(), creditnotetest.NewFakeRepository(), invoicetest.NewFakeRepository()
	bill, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: uuid.NewString(), Kind: openingreceivable.KindBill,
		BillDate: now().AddDate(0, -6, 0), OpenPaise: 40000, ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now(),
	})
	require.NoError(t, err)
	require.NoError(t, openings.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{bill}))
	note, err := creditnote.New(creditnote.NewInput{
		ID: creditnote.ID(uuid.NewString()), TenantID: tid, OpeningReceivableID: bill.ID(), Kind: invoicenumber.KindCreditNote,
		Number: invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 1), Reason: "return", IssuedAt: now(),
		IssuedByMembership: memberid.ID(uuid.NewString()),
		Credit: creditnote.Credit{
			Lines:        []creditnote.Line{{ProductID: uuid.NewString(), HSN: "30049099", TaxablePaise: 100, Units: 1, BilledUnits: 1}},
			TaxablePaise: 100, AmountPaise: 100,
		},
	})
	require.NoError(t, err)
	require.NoError(t, notes.Add(t.Context(), note))
	a := app.Application{
		Commands: app.Commands{ReverseCreditNote: command.NewReverseCreditNoteHandler(command.ReverseCreditNoteDeps{NewRequestID: uuid.NewString,
			UOW: inlineUoW{}, Money: freeMoney{}, Restocks: notes, Openings: openings, Orders: ordertest.NewFakeRepository(),
			Notes: command.MintCreditNoteDeps{
				CreditNotes: notes, Invoices: invoices, Allocator: invoicenumbertest.NewFakeAllocator(), Now: now,
				NewCreditNoteID: func() creditnote.ID { return creditnote.ID(uuid.NewString()) }, Events: noEvents{},
			},
		})},
		Queries: app.Queries{GetCreditNote: query.NewGetCreditNoteHandler(ordertest.NewFakeRepository(), invoices, notes, openings, unusedLeads{})},
	}
	send := func(superAdmin bool) *httptest.ResponseRecorder {
		p := permission.IdentityPermissions.Orders
		c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid.String(), TenantSlug: "acme", IsSuperUser: superAdmin,
			Permissions: []string{p.Orders.ReadAll, p.WriteOffs.Approve}}
		req := httptest.NewRequestWithContext(tenancy.WithID(authn.WithClaims(t.Context(), c), tid), http.MethodPost, "/",
			strings.NewReader(`{"reason":"wrong figure"}`))
		req.SetPathValue("creditNoteId", note.ID().String())
		rec := httptest.NewRecorder()
		handleReverseCreditNote(slog.New(slog.NewTextHandler(io.Discard, nil)), a).ServeHTTP(rec, req)
		return rec
	}

	rec := send(false)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), errCodeSuperAdminRequired)
	rec = send(true)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "debit_note_id")
	rec = send(true)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), errCodeCreditNoteAlreadyReversed)
}
