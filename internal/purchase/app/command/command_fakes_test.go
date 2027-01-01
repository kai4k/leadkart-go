package command_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote/debitnotetest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt/goodsreceipttest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork/jobworktest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material/materialtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder/purchaseordertest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
)

var fixedNow = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func newID() string { return ids.NewV7().String() }

// passThroughUoW runs fn directly: no real transaction (the integration tests prove atomicity).
type passThroughUoW struct{ runs atomic.Int32 }

func (u *passThroughUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(ctx context.Context) error) error {
	u.runs.Add(1)
	return fn(ctx)
}

var _ pg.TenantUnitOfWork = (*passThroughUoW)(nil)

// fakeMaterialLock takes no lock: there is no transaction here (the integration tests prove the locking).
type fakeMaterialLock struct{}

func (fakeMaterialLock) LockMaterials(context.Context, tenancy.ID) error { return nil }

// counter is the gap-free allocator, in memory.
type counter struct{ next map[docnumber.Kind]int64 }

func (c *counter) Allocate(_ context.Context, _ tenancy.ID, _ memberid.ID, kind docnumber.Kind) (int64, error) {
	if c.next == nil {
		c.next = map[docnumber.Kind]int64{}
	}
	c.next[kind]++
	return c.next[kind], nil
}

// fakeJudge stands in for Inventory's receipt judge: it records the lines it was asked and refuses the lines (by line
// number) a test names; every other line is accepted with the warnings the test sets.
type fakeJudge struct {
	asked    [][]command.JudgedLine
	refuse   map[int]command.LineVerdict
	warnings []string
	err      error
}

func (f *fakeJudge) JudgeReceipt(_ context.Context, _ tenancy.ID, lines []command.JudgedLine) ([]command.LineVerdict, error) {
	f.asked = append(f.asked, lines)
	if f.err != nil {
		return nil, f.err
	}
	out := make([]command.LineVerdict, 0, len(lines))
	for _, l := range lines {
		v, refused := f.refuse[l.LineNo]
		if !refused {
			v = command.LineVerdict{Warnings: f.warnings}
		}
		v.LineNo = l.LineNo
		out = append(out, v)
	}
	return out, nil
}

// fakeQuarantine stands in for Inventory's batch read: the units each known batch holds in quarantine.
type fakeQuarantine struct {
	held map[string]int64
	// from maps a batch to the batches re-batched into it.
	from map[string][]string
}

func (f *fakeQuarantine) RebatchedFrom(_ context.Context, _ tenancy.ID, batchID string) ([]string, error) {
	return f.from[batchID], nil
}

func (f *fakeQuarantine) Quarantined(_ context.Context, _ tenancy.ID, batchID string) (int64, error) {
	n, ok := f.held[batchID]
	if !ok {
		return 0, command.ErrBatchNotFound
	}
	return n, nil
}

// fakeCatalogue answers the product facts of the products it knows.
type fakeCatalogue struct{ products map[string]command.ItemFacts }

func (c fakeCatalogue) Product(_ context.Context, _ tenancy.ID, id string) (command.ItemFacts, error) {
	f, ok := c.products[id]
	if !ok {
		return command.ItemFacts{}, command.ErrProductNotFound
	}
	return f, nil
}

type fakeCompany struct {
	state string
	err   error
}

func (c fakeCompany) CompanyGST(_ context.Context, tid tenancy.ID) (company.GST, error) {
	return company.GST{ID: tid.String(), Name: "Medisun Pharma", StateCode: c.state}, c.err
}

type fakeCash struct{ paid int64 }

func (c fakeCash) CashPaidOn(context.Context, tenancy.ID, string, time.Time) (int64, error) {
	return c.paid, nil
}

// world is the module wired on fakes.
type world struct {
	t          *testing.T
	tenantID   tenancy.ID
	actor      memberid.ID
	uow        *passThroughUoW
	money      recordingMoneyLock // the suppliers' money lock, in memory: every lock taken is in money.log
	parties    commandtest.FakeTargetParties
	nums       *counter
	suppliers  *suppliertest.FakeRepository
	materials  *materialtest.FakeRepository
	orders     *purchaseordertest.FakeRepository
	receipts   *goodsreceipttest.FakeRepository
	bills      *billtest.FakeRepository
	payments   *paymenttest.FakeRepository
	apps       *creditapplicationtest.FakeRepository
	openings   *openingpayabletest.FakeRepository
	notes      *debitnotetest.FakeRepository
	challans   *jobworktest.FakeRepository
	judge      *fakeJudge
	quarantine *fakeQuarantine
	products   fakeCatalogue
	productID  string
	// limits is the company's purchase tolerances (the policy defaults unless a test changes them)
	limits fakeTolerances
}

// fakeTolerances answers the company's purchase tolerances.
type fakeTolerances struct{ t command.Tolerances }

func (f fakeTolerances) PurchaseTolerances(context.Context, tenancy.ID) (command.Tolerances, error) {
	return f.t, nil
}

// defaultTolerances are the commerce policy's defaults (no over-receipt, 2%, ₹1).
var defaultTolerances = fakeTolerances{t: command.Tolerances{OverReceiptBps: 0, RateToleranceBps: 200, InvoiceTotalTolerancePaise: 100}}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, tenantID: tenancy.ID(newID()), actor: memberid.ID(newID()), uow: &passThroughUoW{}, money: recordingMoneyLock{log: &lockLog{}}, nums: &counter{},
		suppliers: suppliertest.NewFakeRepository(), materials: materialtest.NewFakeRepository(), orders: purchaseordertest.NewFakeRepository(),
		receipts: goodsreceipttest.NewFakeRepository(), bills: billtest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(),
		apps:     creditapplicationtest.NewFakeRepository(),
		openings: openingpayabletest.NewFakeRepository(),
		notes:    debitnotetest.NewFakeRepository(), challans: jobworktest.NewFakeRepository(), judge: &fakeJudge{}, quarantine: &fakeQuarantine{held: map[string]int64{}}, productID: newID(),
		limits: defaultTolerances}
	w.parties = commandtest.FakeTargetParties{Bills: w.bills, Openings: w.openings}
	w.products = fakeCatalogue{products: map[string]command.ItemFacts{
		w.productID: {Name: "Paracetamol 500", HSN: "3004", GSTRateBps: 500, GSTRateSet: true, Active: true},
	}}
	return w
}

func clock() time.Time { return fixedNow }

// manufacturer creates an active manufacturer in Karnataka (state 29) with its licences.
func (w *world) manufacturer(gstin string) supplier.ID {
	w.t.Helper()
	h := command.NewCreateSupplierHandler(w.suppliers, clock, func() supplier.ID { return supplier.ID(newID()) })
	out, err := h.Handle(w.t.Context(), command.CreateSupplierCommand{TenantID: w.tenantID, Actor: w.actor, Details: supplier.Details{
		Name: "Sun Remedies", Kind: supplier.KindManufacturer, GSTIN: gstin, PaymentTermsDays: 30,
		DrugLicence: "KA-W-22B-12345", MfgLicence: "MFG/KA/123"}})
	require.NoError(w.t, err)
	return out.SupplierID
}

// packingMaker creates an active packing-material supplier in the given state.
func (w *world) packingMaker(state string) supplier.ID {
	w.t.Helper()
	h := command.NewCreateSupplierHandler(w.suppliers, clock, func() supplier.ID { return supplier.ID(newID()) })
	out, err := h.Handle(w.t.Context(), command.CreateSupplierCommand{TenantID: w.tenantID, Actor: w.actor,
		Details: supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: state, PaymentTermsDays: 45}})
	require.NoError(w.t, err)
	return out.SupplierID
}

// carton creates a packing material and returns its id.
func (w *world) carton(onHand int64) material.ID {
	w.t.Helper()
	h := command.NewCreateMaterialHandler(w.materials, clock, func() material.ID { return material.ID(newID()) })
	out, err := h.Handle(w.t.Context(), command.CreateMaterialCommand{TenantID: w.tenantID, Actor: w.actor,
		Details: material.Details{Name: "Carton 10x10", Unit: "nos", HSN: "4819", GSTRateBps: 1800}})
	require.NoError(w.t, err)
	if onHand > 0 {
		adj := command.NewChangeMaterialHandler(w.uow, fakeMaterialLock{}, w.materials, clock, newID)
		_, err = adj.Handle(w.t.Context(), command.ChangeMaterialCommand{TenantID: w.tenantID, Actor: w.actor, MaterialID: out.MaterialID,
			Change: command.MaterialAdjust, Delta: onHand, Reason: "opening stock"})
		require.NoError(w.t, err)
	}
	return out.MaterialID
}

// importedTrader adds an imported trading supplier in Maharashtra with the given drug licence ("" is the
// gap an import may leave).
func (w *world) importedTrader(drugLicence string) supplier.ID {
	w.t.Helper()
	id := supplier.ID(newID())
	s, err := supplier.NewImported(supplier.NewInput{ID: id, TenantID: w.tenantID, Actor: w.actor, Now: fixedNow,
		Details: supplier.Details{Name: "Trade House", Kind: supplier.KindSupplier, StateCode: "27", PaymentTermsDays: 30, DrugLicence: drugLicence}}, anOrigin())
	require.NoError(w.t, err)
	require.NoError(w.t, w.suppliers.Add(w.t.Context(), s))
	return id
}

// importedUnderKey adds a supplier an earlier import landed under key: what makes the key already there.
func (w *world) importedUnderKey(key string) supplier.ID {
	w.t.Helper()
	id := supplier.ID(newID())
	s, err := supplier.NewImported(supplier.NewInput{ID: id, TenantID: w.tenantID, Actor: w.actor, Now: fixedNow,
		Details: supplier.Details{Name: "Earlier", Kind: supplier.KindPacking, StateCode: "27"}},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: key})
	require.NoError(w.t, err)
	require.NoError(w.t, w.suppliers.AddMany(w.t.Context(), w.tenantID, []*supplier.Supplier{s}))
	w.suppliers.AddManyCalls = 0
	return id
}

type fakeSeller struct{}

func (fakeSeller) Seller(context.Context, tenancy.ID, time.Time) (company.Seller, error) {
	return company.Seller{}, nil
}
