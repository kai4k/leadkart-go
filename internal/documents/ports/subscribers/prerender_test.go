package subscribers_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

type renderStub struct {
	got []command.RenderDocumentCommand
	err error
}

func (r *renderStub) Handle(_ context.Context, cmd command.RenderDocumentCommand) (command.RenderResult, error) {
	r.got = append(r.got, cmd)
	if r.err != nil {
		return command.RenderResult{}, r.err
	}
	return command.RenderResult{}, nil
}

func TestPrerender_IssuedDocumentsAreArchivedAsPrintFiles(t *testing.T) {
	t.Parallel()
	stub := &renderStub{}
	p := subscribers.NewPrerender(stub, slog.New(slog.DiscardHandler))
	tenant, debit, challan, consignment := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	require.NoError(t, p.HandleInvoiceIssued(t.Context(), &ordersevents.InvoiceIssuedV1{TenantIDClaim: tenant, InvoiceID: "i"}))
	require.NoError(t, p.HandleCreditNoteIssued(t.Context(), &ordersevents.CreditNoteIssuedV1{TenantIDClaim: tenant, CreditNoteID: "c"}))
	require.NoError(t, p.HandleReceiptRecorded(t.Context(), &ordersevents.ReceiptRecordedV2{TenantIDClaim: tenant, ReceiptID: "r"}))
	require.NoError(t, p.HandleDebitNoteIssued(t.Context(), &purchaseevents.DebitNoteIssuedV1{TenantIDClaim: tenant, NoteID: debit}))
	require.NoError(t, p.HandleJobWorkSent(t.Context(), &purchaseevents.JobWorkSentV1{TenantIDClaim: tenant, ChallanID: challan}))
	require.NoError(t, p.HandleConsignmentNoteDispatched(t.Context(), &dispatchevents.ConsignmentNoteDispatchedV1{TenantIDClaim: tenant, ConsignmentNoteID: consignment}))

	require.Len(t, stub.got, 6)
	for i, want := range []struct {
		kind kind.Slug
		id   string
	}{{kind.Invoice, "i"}, {kind.CreditNote, "c"}, {kind.Receipt, "r"}, {kind.DebitNote, debit.String()}, {kind.JobWorkChallan, challan.String()}, {kind.PackingSlip, consignment.String()}} {
		assert.Equal(t, want.kind, stub.got[i].Kind)
		assert.Equal(t, want.id, stub.got[i].SourceID)
		assert.Equal(t, tenant.String(), string(stub.got[i].TenantID))
		assert.Equal(t, rendition.VariantPrint, stub.got[i].Variant)
		assert.Equal(t, rendition.TriggerIssued, stub.got[i].Trigger)
	}
}

func TestPrerender_OnlyAnOutageIsRetried(t *testing.T) {
	t.Parallel()
	down := errors.New("database down")
	for err, retried := range map[error]bool{
		printdoc.ErrSourceNotFound: false, printdoc.ErrSourceNotReady: false, down: true,
	} {
		p := subscribers.NewPrerender(&renderStub{err: err}, slog.New(slog.DiscardHandler))
		got := p.HandleInvoiceIssued(t.Context(), &ordersevents.InvoiceIssuedV1{})
		if retried {
			assert.ErrorIs(t, got, err)
		} else {
			assert.NoError(t, got)
		}
	}
}

func TestPrerender_NoHandlerIsReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.Handlers(subscribers.NewPrerender(&renderStub{}, slog.New(slog.DiscardHandler)))
	assert.Len(t, handlers, 6)
	assert.Empty(t, messaging.ReplaySafeHandlerNames(handlers))
}
