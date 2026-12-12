package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// LandFunc runs one kind's own import handler in its retry mode (ADR 0081): inside the caller's
// transaction, the rows landed under req.ImportID, holding nothing.
type LandFunc[R any] func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[R]) (bulkimport.LandingResult, error) // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.

// rowLander is a [importscommand.RowLander] over one kind's handler.
type rowLander[R any] struct{ land LandFunc[R] } // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.

// RowLanderOf binds the Import inbox's retry to one kind's import handler: each payload is decoded
// strictly into the kind's row (importscommand.DecodePayloads) and the rows land as one retry chunk of
// the import that held them, the handler's chunk event included. There is no second landing path.
func RowLanderOf[R any](land LandFunc[R]) importscommand.RowLander { // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	return rowLander[R]{land: land}
}

// Land decodes the payloads and lands them through the kind's handler; the outcomes come back in
// payload order.
func (l rowLander[R]) Land(ctx context.Context, in importscommand.LandRows) ([]bulkimport.Landed, error) {
	rows, err := importscommand.DecodePayloads[R](in.Payloads)
	if err != nil {
		return nil, err
	}
	res, err := l.land(ctx, in.TenantID, in.Actor, bulkimport.LandingRequest[R]{ImportID: in.ImportID, FileName: in.FileName, Rows: rows})
	if err != nil {
		return nil, err
	}
	if len(res.Rows) != len(rows) {
		return nil, fmt.Errorf("retry %s: %d outcomes for %d rows", in.Kind, len(res.Rows), len(rows))
	}
	return res.Rows, nil
}

// ImportHandlers are the per-row kinds' import handlers, as their modules' apps hold them.
type ImportHandlers struct {
	Suppliers        *purchasecommand.ImportSuppliersHandler
	Products         *inventorycommand.ImportProductsHandler
	Batches          *inventorycommand.ImportBatchesHandler
	CustomerAccounts *orderscommand.ImportCustomerAccountsHandler
	OpeningBills     *orderscommand.ImportOpeningBillsHandler
}

// ImportLanders is the Import inbox's lander of every per-row kind, each over that kind's own handler
// with Retry set; customers and opening_payables, retried by their own modules, refuse.
func ImportLanders(h ImportHandlers) map[bulkimport.Kind]importscommand.RowLander {
	return map[bulkimport.Kind]importscommand.RowLander{
		bulkimport.KindSuppliers:          RowLanderOf(h.suppliers),
		bulkimport.KindProducts:           RowLanderOf(h.products),
		bulkimport.KindBatches:            RowLanderOf(h.batches),
		bulkimport.KindCustomerAccounts:   RowLanderOf(h.customerAccounts),
		bulkimport.KindOpeningReceivables: RowLanderOf(h.openingBills),
		bulkimport.KindCustomers:          retriedByItsModule{kind: bulkimport.KindCustomers},
		bulkimport.KindOpeningPayables:    retriedByItsModule{kind: bulkimport.KindOpeningPayables},
	}
}

// retryOf is the retry the Import inbox's own retry lands n rows with: it knows no row ids or versions
// (the inbox settles its rows itself), only that the rows are a retry.
//
// Interim: deleted with the inbox's synchronous retry (design 2026-12-12 §4.2.3).
func retryOf(n int) *bulkimport.RetryOf {
	return &bulkimport.RetryOf{Rows: make([]bulkimport.RowRef, n)}
}

func (h ImportHandlers) suppliers(ctx context.Context, tid tenant.ID, a bulkimport.Actor, req bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]) (bulkimport.LandingResult, error) {
	return h.Suppliers.Handle(ctx, purchasecommand.ImportSuppliersCommand{TenantID: tid, Actor: a, Request: req, Retry: true})
}

func (h ImportHandlers) products(ctx context.Context, tid tenant.ID, a bulkimport.Actor, req bulkimport.LandingRequest[inventorycommand.ImportProductRow]) (bulkimport.LandingResult, error) {
	return h.Products.Handle(ctx, inventorycommand.ImportProductsCommand{TenantID: tid, Actor: a, Request: req, Retry: retryOf(len(req.Rows))})
}

func (h ImportHandlers) batches(ctx context.Context, tid tenant.ID, a bulkimport.Actor, req bulkimport.LandingRequest[inventorycommand.ImportBatchRow]) (bulkimport.LandingResult, error) {
	return h.Batches.Handle(ctx, inventorycommand.ImportBatchesCommand{TenantID: tid, Actor: a, Request: req, Retry: retryOf(len(req.Rows))})
}

func (h ImportHandlers) customerAccounts(ctx context.Context, tid tenant.ID, a bulkimport.Actor, req bulkimport.LandingRequest[orderscommand.ImportCustomerRow]) (bulkimport.LandingResult, error) {
	return h.CustomerAccounts.Handle(ctx, orderscommand.ImportCustomerAccountsCommand{TenantID: tid, Actor: a, Request: req, Retry: true})
}

func (h ImportHandlers) openingBills(ctx context.Context, tid tenant.ID, a bulkimport.Actor, req bulkimport.LandingRequest[orderscommand.ImportOpeningBillRow]) (bulkimport.LandingResult, error) {
	return h.OpeningBills.Handle(ctx, orderscommand.ImportOpeningBillsCommand{TenantID: tid, Actor: a, Request: req, Retry: true})
}

// errRetriedByItsModule is a retry from the Import inbox of a kind whose rows its own module retries
// (design 2026-12-12 §4.2.3: POST /<kind route>/bulk/retry). No route lands rows of these kinds yet,
// so the inbox holds none; the old inbox retry, deleted by Task X3, never lands them.
var errRetriedByItsModule = errors.New("bridges: rows of this kind are retried by their own module")

// retriedByItsModule is the Import inbox's lander of such a kind: it refuses.
type retriedByItsModule struct{ kind bulkimport.Kind }

// Land refuses: see [errRetriedByItsModule].
func (l retriedByItsModule) Land(context.Context, importscommand.LandRows) ([]bulkimport.Landed, error) {
	return nil, fmt.Errorf("retry %s: %w", l.kind, errRetriedByItsModule)
}
