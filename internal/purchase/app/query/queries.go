package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// ErrInvalidFilter is returned for a filter value outside its closed set (HTTP 400).
var ErrInvalidFilter = errors.New("purchase query: invalid filter")

// ErrInvalidMissingFilter is a ?missing= value that names no gap of the record listed (HTTP 400
// invalid_missing_filter, the code every module's ?missing= answers).
var ErrInvalidMissingFilter = errors.New("purchase query: invalid missing filter")

// Page is the keyset position of a list: the cursor of the row after which the page starts and the
// page size (already clamped by the caller).
type Page struct {
	Cursor   pagination.Cursor
	PageSize int
	// Q is the list's search text as typed (trimmed, 2..100 characters; "" = none); the handler
	// resolves it into Search before the reader runs (search.go).
	Q      string
	Search Search
}

// SupplierNamer answers the display names of suppliers, for the documents that carry only their id.
type SupplierNamer interface {
	SupplierNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error)
}

func supplierName(ctx context.Context, n SupplierNamer, tenantID tenancy.ID, id string) (string, error) {
	m, err := n.SupplierNames(ctx, tenantID, []string{id})
	if err != nil {
		return "", fmt.Errorf("purchase query: supplier name: %w", err)
	}
	return m[id], nil
}

// ----- suppliers ---------------------------------------------------------------

// SupplierFilter narrows the supplier list: Active is "", "active" or "inactive"; Kind is "" or a supplier kind;
// Missing is "" or a supplier gap (supplier.GapFields: the suppliers that miss their state or that licence).
type SupplierFilter struct {
	Active  string
	Kind    string
	Missing string
}

// SupplierReader is the read port behind the supplier queries.
type SupplierReader interface {
	SupplierSearcher
	ListPage(ctx context.Context, tenantID tenancy.ID, f SupplierFilter, p Page) (pagination.Page[SupplierRow], error)
	Options(ctx context.Context, tenantID tenancy.ID, prefix string, limit int) ([]SupplierOption, error)
	Balance(ctx context.Context, tenantID tenancy.ID, supplierID string) (outstanding, onAccount int64, err error)
}

// ListSuppliersQuery is the input of GET /purchase/suppliers.
type ListSuppliersQuery struct {
	TenantID tenancy.ID
	Filter   SupplierFilter
	Page     Page
}

// ListSuppliersHandler lists suppliers, newest first.
type ListSuppliersHandler struct{ r SupplierReader }

// NewListSuppliersHandler wires the handler.
func NewListSuppliersHandler(r SupplierReader) ListSuppliersHandler {
	return ListSuppliersHandler{r: r}
}

// Handle returns one page.
func (h ListSuppliersHandler) Handle(ctx context.Context, q ListSuppliersQuery) (pagination.Page[SupplierRow], error) {
	if q.Filter.Active != "" && q.Filter.Active != "active" && q.Filter.Active != "inactive" {
		return pagination.Page[SupplierRow]{}, fmt.Errorf("%w: active", ErrInvalidFilter)
	}
	if q.Filter.Kind != "" && !supplier.Kind(q.Filter.Kind).IsValid() {
		return pagination.Page[SupplierRow]{}, fmt.Errorf("%w: kind", ErrInvalidFilter)
	}
	if q.Filter.Missing != "" && !slices.Contains(supplier.GapFields(), q.Filter.Missing) {
		return pagination.Page[SupplierRow]{}, fmt.Errorf("%w: missing", ErrInvalidMissingFilter)
	}
	p, err := resolveSearch(ctx, h.r, q.TenantID, q.Page, "")
	if err != nil {
		return pagination.Page[SupplierRow]{}, err
	}
	return h.r.ListPage(ctx, q.TenantID, q.Filter, p)
}

// SupplierOptionsQuery is the input of GET /purchase/suppliers/options.
type SupplierOptionsQuery struct {
	TenantID tenancy.ID
	// Q is the start of the name; empty lists every one.
	Q string
}

// SupplierOptionsHandler lists the supplier picker entries.
type SupplierOptionsHandler struct{ r SupplierReader }

// NewSupplierOptionsHandler wires the handler.
func NewSupplierOptionsHandler(r SupplierReader) SupplierOptionsHandler {
	return SupplierOptionsHandler{r: r}
}

// OptionsLimit bounds a picker.
const OptionsLimit = 500

// Options is one picker's worth of entries; Truncated says more match.
type Options[T SupplierOption | MaterialOption] struct {
	Items     []T
	Truncated bool
}

func firstOptions[T SupplierOption | MaterialOption](all []T, err error) (Options[T], error) {
	if err != nil || len(all) <= OptionsLimit {
		return Options[T]{Items: all}, err
	}
	return Options[T]{Items: all[:OptionsLimit], Truncated: true}, nil
}

// Handle returns the picker entries.
func (h SupplierOptionsHandler) Handle(ctx context.Context, q SupplierOptionsQuery) (Options[SupplierOption], error) {
	return firstOptions(h.r.Options(ctx, q.TenantID, q.Q, OptionsLimit+1))
}

// GetSupplierQuery is the input of GET /purchase/suppliers/{id}.
type GetSupplierQuery struct {
	TenantID   tenancy.ID
	SupplierID supplier.ID
	// WithBalance reads what is owed to the supplier and the advances paid (money: the caller reads bills
	// or payments).
	WithBalance bool
}

// GetSupplierHandler reads one supplier with what is owed to it.
type GetSupplierHandler struct {
	repo SupplierGetter
	r    SupplierReader
}

// NewGetSupplierHandler wires the handler.
func NewGetSupplierHandler(repo SupplierGetter, r SupplierReader) GetSupplierHandler {
	return GetSupplierHandler{repo: repo, r: r}
}

// Handle returns the supplier or supplier.ErrNotFound.
func (h GetSupplierHandler) Handle(ctx context.Context, q GetSupplierQuery) (SupplierView, error) {
	s, err := h.repo.GetByID(ctx, q.TenantID, q.SupplierID)
	if err != nil {
		return SupplierView{}, err
	}
	if !q.WithBalance {
		return SupplierView{Supplier: s}, nil
	}
	out, onAcc, err := h.r.Balance(ctx, q.TenantID, q.SupplierID.String())
	if err != nil {
		return SupplierView{}, fmt.Errorf("purchase query: supplier balance: %w", err)
	}
	return SupplierView{Supplier: s, BalanceShown: true, OutstandingPaise: out, OnAccountPaise: onAcc}, nil
}

// ----- materials ---------------------------------------------------------------

// MaterialReader is the read port behind the packing-material queries.
type MaterialReader interface {
	ListPage(ctx context.Context, tenantID tenancy.ID, active string, p Page) (pagination.Page[MaterialRow], error)
	Options(ctx context.Context, tenantID tenancy.ID, prefix string, limit int) ([]MaterialOption, error)
	Movements(ctx context.Context, tenantID tenancy.ID, materialID string, p Page) (pagination.Page[MovementRow], error)
}

// ListMaterialsQuery is the input of GET /purchase/materials; Active is "", "active" or "inactive".
type ListMaterialsQuery struct {
	TenantID tenancy.ID
	Active   string
	Page     Page
}

// ListMaterialsHandler lists packing materials, newest first.
type ListMaterialsHandler struct{ r MaterialReader }

// NewListMaterialsHandler wires the handler.
func NewListMaterialsHandler(r MaterialReader) ListMaterialsHandler {
	return ListMaterialsHandler{r: r}
}

// Handle returns one page.
func (h ListMaterialsHandler) Handle(ctx context.Context, q ListMaterialsQuery) (pagination.Page[MaterialRow], error) {
	if q.Active != "" && q.Active != "active" && q.Active != "inactive" {
		return pagination.Page[MaterialRow]{}, fmt.Errorf("%w: active", ErrInvalidFilter)
	}
	return h.r.ListPage(ctx, q.TenantID, q.Active, q.Page)
}

// MaterialOptionsQuery is the input of GET /purchase/materials/options.
type MaterialOptionsQuery struct {
	TenantID tenancy.ID
	// Q is the start of the name; empty lists every one.
	Q string
}

// MaterialOptionsHandler lists the material picker entries.
type MaterialOptionsHandler struct{ r MaterialReader }

// NewMaterialOptionsHandler wires the handler.
func NewMaterialOptionsHandler(r MaterialReader) MaterialOptionsHandler {
	return MaterialOptionsHandler{r: r}
}

// Handle returns the picker entries.
func (h MaterialOptionsHandler) Handle(ctx context.Context, q MaterialOptionsQuery) (Options[MaterialOption], error) {
	return firstOptions(h.r.Options(ctx, q.TenantID, q.Q, OptionsLimit+1))
}

// GetMaterialQuery is the input of GET /purchase/materials/{id}.
type GetMaterialQuery struct {
	TenantID   tenancy.ID
	MaterialID material.ID
}

// GetMaterialHandler reads one packing material.
type GetMaterialHandler struct{ repo MaterialGetter }

// NewGetMaterialHandler wires the handler.
func NewGetMaterialHandler(repo MaterialGetter) GetMaterialHandler {
	return GetMaterialHandler{repo: repo}
}

// Handle returns the material or material.ErrNotFound.
func (h GetMaterialHandler) Handle(ctx context.Context, q GetMaterialQuery) (MaterialStock, error) {
	m, err := h.repo.GetByID(ctx, q.TenantID, q.MaterialID)
	if err != nil {
		return MaterialStock{}, err
	}
	return MaterialStock{Material: m}, nil
}

// ListMaterialMovementsQuery is the input of GET /purchase/materials/{id}/movements.
type ListMaterialMovementsQuery struct {
	TenantID   tenancy.ID
	MaterialID material.ID
	Page       Page
}

// ListMaterialMovementsHandler lists one material's ledger, newest first.
type ListMaterialMovementsHandler struct {
	repo MaterialGetter
	r    MaterialReader
}

// NewListMaterialMovementsHandler wires the handler.
func NewListMaterialMovementsHandler(repo MaterialGetter, r MaterialReader) ListMaterialMovementsHandler {
	return ListMaterialMovementsHandler{repo: repo, r: r}
}

// Handle returns one page; material.ErrNotFound for a material that is not the company's.
func (h ListMaterialMovementsHandler) Handle(ctx context.Context, q ListMaterialMovementsQuery) (pagination.Page[MovementRow], error) {
	if _, err := h.repo.GetByID(ctx, q.TenantID, q.MaterialID); err != nil {
		return pagination.Page[MovementRow]{}, err
	}
	return h.r.Movements(ctx, q.TenantID, q.MaterialID.String(), q.Page)
}

// ----- purchase orders -----------------------------------------------------------

// DateRange keeps the documents dated From to To, both inclusive; a zero end is open.
type DateRange struct{ From, To time.Time }

// OrderFilter narrows the order list. View is "", "open" (draft excluded: placed and part received),
// "awaiting" (placed and part received) or a single state; Supplier is a supplier id or "".
type OrderFilter struct {
	View     string
	Supplier string
	// Dates are the business days the order was made on.
	Dates DateRange
}

// States turns the view into the states the reader filters on (empty = all); ok is false for an unknown view.
func (f OrderFilter) States() (states []string, ok bool) {
	switch f.View {
	case "":
		return nil, true
	case "open", "awaiting":
		return []string{string(purchaseorder.StatePlaced), string(purchaseorder.StatePartReceived)}, true
	case string(purchaseorder.StateDraft), string(purchaseorder.StatePlaced), string(purchaseorder.StatePartReceived),
		string(purchaseorder.StateReceived), string(purchaseorder.StateShortClosed), string(purchaseorder.StateCancelled):
		return []string{f.View}, true
	}
	return nil, false
}

// OrderReader is the read port behind the purchase-order queries.
type OrderReader interface {
	SupplierSearcher
	ListPage(ctx context.Context, tenantID tenancy.ID, states []string, f OrderFilter, p Page) (pagination.Page[OrderRow], error)
	ReceiptsOf(ctx context.Context, tenantID tenancy.ID, orderID string) ([]LinkedDoc, error)
}

// ListOrdersQuery is the input of GET /purchase/orders.
type ListOrdersQuery struct {
	TenantID tenancy.ID
	Filter   OrderFilter
	Page     Page
}

// ListOrdersHandler lists purchase orders, newest first.
type ListOrdersHandler struct{ r OrderReader }

// NewListOrdersHandler wires the handler.
func NewListOrdersHandler(r OrderReader) ListOrdersHandler { return ListOrdersHandler{r: r} }

// Handle returns one page.
func (h ListOrdersHandler) Handle(ctx context.Context, q ListOrdersQuery) (pagination.Page[OrderRow], error) {
	states, ok := q.Filter.States()
	if !ok {
		return pagination.Page[OrderRow]{}, fmt.Errorf("%w: state", ErrInvalidFilter)
	}
	p, err := resolveSearch(ctx, h.r, q.TenantID, q.Page, docnumber.KindPurchaseOrder)
	if err != nil {
		return pagination.Page[OrderRow]{}, err
	}
	return h.r.ListPage(ctx, q.TenantID, states, q.Filter, p)
}

// GetOrderQuery is the input of GET /purchase/orders/{id}.
type GetOrderQuery struct {
	TenantID tenancy.ID
	OrderID  purchaseorder.ID
}

// GetOrderHandler reads one order with its supplier and its receipts.
type GetOrderHandler struct {
	repo  OrderGetter
	r     OrderReader
	names SupplierNamer
}

// NewGetOrderHandler wires the handler.
func NewGetOrderHandler(repo OrderGetter, r OrderReader, names SupplierNamer) GetOrderHandler {
	return GetOrderHandler{repo: repo, r: r, names: names}
}

// Handle returns the order or purchaseorder.ErrNotFound.
func (h GetOrderHandler) Handle(ctx context.Context, q GetOrderQuery) (OrderView, error) {
	po, err := h.repo.GetByID(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return OrderView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, po.SupplierID())
	if err != nil {
		return OrderView{}, err
	}
	receipts, err := h.r.ReceiptsOf(ctx, q.TenantID, q.OrderID.String())
	if err != nil {
		return OrderView{}, fmt.Errorf("purchase query: receipts of order: %w", err)
	}
	return OrderView{Order: po, SupplierName: name, Receipts: receipts}, nil
}

// ----- goods receipts --------------------------------------------------------------

// ReceiptFilter narrows the receipt list: ToBill lists only receipts not fully billed, Status one
// goodsreceipt status.
type ReceiptFilter struct {
	ToBill   bool
	Supplier string
	Status   string
	// Dates are the days the goods were received on.
	Dates DateRange
}

// ReceiptReader is the read port behind the goods-receipt queries.
type ReceiptReader interface {
	RefSearcher
	ListPage(ctx context.Context, tenantID tenancy.ID, f ReceiptFilter, p Page) (pagination.Page[ReceiptRow], error)
	BillsOf(ctx context.Context, tenantID tenancy.ID, receiptID string) ([]LinkedDoc, error)
}

// ListReceiptsQuery is the input of GET /purchase/goods-receipts.
type ListReceiptsQuery struct {
	TenantID tenancy.ID
	Filter   ReceiptFilter
	Page     Page
}

// ListReceiptsHandler lists goods receipts, newest first.
type ListReceiptsHandler struct{ r ReceiptReader }

// NewListReceiptsHandler wires the handler.
func NewListReceiptsHandler(r ReceiptReader) ListReceiptsHandler { return ListReceiptsHandler{r: r} }

// Handle returns one page.
func (h ListReceiptsHandler) Handle(ctx context.Context, q ListReceiptsQuery) (pagination.Page[ReceiptRow], error) {
	f := q.Filter
	switch goodsreceipt.Status(f.Status) {
	case "":
	case goodsreceipt.StatusPending, goodsreceipt.StatusReceived, goodsreceipt.StatusFailed, goodsreceipt.StatusCancelling, goodsreceipt.StatusCancelled:
		// only a received receipt is ever to bill, and the to-bill pages hold nothing else
		if f.ToBill {
			if goodsreceipt.Status(f.Status) != goodsreceipt.StatusReceived {
				return pagination.Page[ReceiptRow]{}, nil
			}
			f.Status = ""
		}
	default:
		return pagination.Page[ReceiptRow]{}, fmt.Errorf("%w: status", ErrInvalidFilter)
	}
	p, err := resolveRefSearch(ctx, h.r, q.TenantID, q.Page, docnumber.KindGoodsReceipt)
	if err != nil {
		return pagination.Page[ReceiptRow]{}, err
	}
	return h.r.ListPage(ctx, q.TenantID, f, p)
}

// GetReceiptQuery is the input of GET /purchase/goods-receipts/{id}.
type GetReceiptQuery struct {
	TenantID  tenancy.ID
	ReceiptID goodsreceipt.ID
}

// GetReceiptHandler reads one receipt with its supplier and the bills that cover it.
type GetReceiptHandler struct {
	repo    ReceiptGetter
	r       ReceiptReader
	names   SupplierNamer
	members MemberNamer
	notes   LiveNoteLister
}

// NewGetReceiptHandler wires the handler.
func NewGetReceiptHandler(repo ReceiptGetter, r ReceiptReader, names SupplierNamer, members MemberNamer, notes LiveNoteLister) GetReceiptHandler {
	return GetReceiptHandler{repo: repo, r: r, names: names, members: members, notes: notes}
}

// Handle returns the receipt or goodsreceipt.ErrNotFound.
func (h GetReceiptHandler) Handle(ctx context.Context, q GetReceiptQuery) (ReceiptView, error) {
	g, err := h.repo.GetByID(ctx, q.TenantID, q.ReceiptID)
	if err != nil {
		return ReceiptView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, g.SupplierID())
	if err != nil {
		return ReceiptView{}, err
	}
	bills, err := h.r.BillsOf(ctx, q.TenantID, q.ReceiptID.String())
	if err != nil {
		return ReceiptView{}, fmt.Errorf("purchase query: bills of receipt: %w", err)
	}
	notes, err := h.notes.ListLiveOfSupplier(ctx, q.TenantID, g.SupplierID())
	if err != nil {
		return ReceiptView{}, fmt.Errorf("purchase query: debit notes of receipt: %w", err)
	}
	v := ReceiptView{Receipt: g, SupplierName: name, Bills: bills, HasDebitNote: debitnote.NamesReceipt(notes, q.ReceiptID.String())}
	if by := g.Cancellation().RequestedBy.String(); by != "" {
		members, err := h.members.MemberNames(ctx, q.TenantID, []string{by})
		if err != nil {
			return ReceiptView{}, err
		}
		v.CancelRequestedByName = members[by]
	}
	return v, nil
}

// ----- bills and payables -----------------------------------------------------------

// BillFilter narrows the bill list to one supplier, one bill status and a range of bill dates.
type BillFilter struct {
	Supplier string
	Status   string
	Dates    DateRange
}

// BillReader is the read port behind the bill and payables queries.
type BillReader interface {
	RefSearcher
	ListPage(ctx context.Context, tenantID tenancy.ID, f BillFilter, p Page) (pagination.Page[BillRow], error)
	Payables(ctx context.Context, tenantID tenancy.ID, f PayablesFilter, p Page) (pagination.Page[PayableRow], error)
	// CountPayables counts what Payables would list, at most limit.
	CountPayables(ctx context.Context, tenantID tenancy.ID, f PayablesFilter, limit int) (int, error)
	Ageing(ctx context.Context, tenantID tenancy.ID, today time.Time) (Ageing, error)
}

// ListBillsQuery is the input of GET /purchase/bills.
type ListBillsQuery struct {
	TenantID tenancy.ID
	Supplier string
	Status   string
	Dates    DateRange
	Page     Page
}

// ListBillsHandler lists bills, newest first.
type ListBillsHandler struct{ r BillReader }

// NewListBillsHandler wires the handler.
func NewListBillsHandler(r BillReader) ListBillsHandler { return ListBillsHandler{r: r} }

// Handle returns one page.
func (h ListBillsHandler) Handle(ctx context.Context, q ListBillsQuery) (pagination.Page[BillRow], error) {
	switch bill.Status(q.Status) {
	case "", bill.StatusLive, bill.StatusCancelled:
	default:
		return pagination.Page[BillRow]{}, fmt.Errorf("%w: status", ErrInvalidFilter)
	}
	p, err := resolveRefSearch(ctx, h.r, q.TenantID, q.Page, docnumber.KindBill)
	if err != nil {
		return pagination.Page[BillRow]{}, err
	}
	return h.r.ListPage(ctx, q.TenantID, BillFilter{Supplier: q.Supplier, Status: q.Status, Dates: q.Dates}, p)
}

// GetBillQuery is the input of GET /purchase/bills/{id}.
type GetBillQuery struct {
	TenantID tenancy.ID
	BillID   bill.ID
}

// GetBillHandler reads one bill with its supplier.
type GetBillHandler struct {
	repo     BillGetter
	names    SupplierNamer
	members  MemberNamer
	releases ReleaseCounter
	notes    LiveNoteLister
}

// NewGetBillHandler wires the handler.
func NewGetBillHandler(repo BillGetter, names SupplierNamer, members MemberNamer, releases ReleaseCounter, notes LiveNoteLister) GetBillHandler {
	return GetBillHandler{repo: repo, names: names, members: members, releases: releases, notes: notes}
}

// Handle returns the bill or bill.ErrNotFound.
func (h GetBillHandler) Handle(ctx context.Context, q GetBillQuery) (BillView, error) {
	b, err := h.repo.GetByID(ctx, q.TenantID, q.BillID)
	if err != nil {
		return BillView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, b.SupplierID())
	if err != nil {
		return BillView{}, err
	}
	v := BillView{Bill: b, SupplierName: name}
	if b.Status() != bill.StatusCancelled {
		if v.DebitableQty, err = h.debitableQty(ctx, q.TenantID, b); err != nil {
			return BillView{}, fmt.Errorf("purchase query: debit notes of bill: %w", err)
		}
		return v, nil
	}
	by := b.Cancellation().By.String()
	names, err := h.members.MemberNames(ctx, tenancy.ID(q.TenantID), []string{by})
	if err != nil {
		return BillView{}, err
	}
	releases := b.ReceiptReleases()
	ids := make([]string, len(releases))
	for i, r := range releases {
		ids[i] = r.ReceiptID
	}
	released, err := h.releases.ReleasedReceiptCount(ctx, q.TenantID, b.ID(), ids)
	if err != nil {
		return BillView{}, err
	}
	v.CancelledByName, v.ReceiptsReleased = names[by], released == len(ids)
	return v, nil
}

// debitableQty is, line by line, the billed units no live debit note has taken money for.
func (h GetBillHandler) debitableQty(ctx context.Context, tenantID tenancy.ID, b *bill.Bill) ([]int64, error) {
	grnIDs := make([]string, len(b.Lines()))
	for i, l := range b.Lines() {
		grnIDs[i] = l.GRNID
	}
	bills, err := h.repo.ListLiveByReceipts(ctx, tenantID, b.SupplierID(), grnIDs)
	if err != nil {
		return nil, err
	}
	notes, err := h.notes.ListLiveOfSupplier(ctx, tenantID, b.SupplierID())
	if err != nil {
		return nil, err
	}
	ledger := debitnote.NewLedger(debitnote.SlotsOf(bills), notes)
	left := make([]int64, len(b.Lines()))
	for i, l := range b.Lines() {
		left[i] = max(l.Qty-ledger.Taken(b.ID().String(), i+1).Qty, 0)
	}
	return left, nil
}

// Buckets are the days-past-due ageing buckets of the payables list.
var buckets = map[string][2]*int{
	"not_due": {nil, nil}, // handled below: days_past_due < 1
	"1_15":    {ptr(1), ptr(15)},
	"16_30":   {ptr(16), ptr(30)},
	"31_60":   {ptr(31), ptr(60)},
	"over_60": {ptr(61), nil},
}

func ptr(v int) *int { return &v }

// PayablesFilter narrows the payables list: Bucket is "", "not_due", "1_15", "16_30", "31_60" or
// "over_60" (days past due); Supplier is a supplier id or "". MinDays and MaxDays are the bucket's
// bounds on days past due (nil = open); Today is the company's business day.
type PayablesFilter struct {
	Bucket   string
	Supplier string
	Today    time.Time
	MinDays  *int
	MaxDays  *int
	// Missing narrows to the rows with that gap ("" = every row): bill_number, the opening bills imported
	// without a number, the only gap a payable has. Another value is [ErrInvalidMissingFilter].
	Missing string
}

// ResolveBucket sets MinDays and MaxDays from the bucket name; ok is false for an unknown bucket.
func (f *PayablesFilter) ResolveBucket() bool {
	switch f.Bucket {
	case "":
		return true
	case "not_due":
		f.MaxDays = ptr(0)
		return true
	}
	b, ok := buckets[f.Bucket]
	if !ok {
		return false
	}
	f.MinDays, f.MaxDays = b[0], b[1]
	return true
}

// ListPayablesQuery is the input of GET /purchase/payables.
type ListPayablesQuery struct {
	TenantID tenancy.ID
	Filter   PayablesFilter
	Page     Page
}

// ListPayablesHandler lists what is owed, by due date.
type ListPayablesHandler struct{ r BillReader }

// NewListPayablesHandler wires the handler.
func NewListPayablesHandler(r BillReader) ListPayablesHandler { return ListPayablesHandler{r: r} }

// Handle returns one page.
func (h ListPayablesHandler) Handle(ctx context.Context, q ListPayablesQuery) (pagination.Page[PayableRow], error) {
	f, err := q.Filter.checked()
	if err != nil {
		return pagination.Page[PayableRow]{}, err
	}
	return h.r.Payables(ctx, q.TenantID, f, q.Page)
}

// Count counts what [ListPayablesHandler.Handle] would list, at most limit.
func (h ListPayablesHandler) Count(ctx context.Context, q ListPayablesQuery, limit int) (int, error) {
	f, err := q.Filter.checked()
	if err != nil {
		return 0, err
	}
	return h.r.CountPayables(ctx, q.TenantID, f, limit)
}

// checked is the filter with its bucket resolved; it refuses a bucket or gap the list does not have.
func (f PayablesFilter) checked() (PayablesFilter, error) {
	if !f.ResolveBucket() {
		return f, fmt.Errorf("%w: bucket", ErrInvalidFilter)
	}
	if f.Missing != "" && f.Missing != openingpayable.FieldBillNumber {
		return f, fmt.Errorf("%w: missing", ErrInvalidMissingFilter)
	}
	return f, nil
}

// PayablesAgeingQuery is the input of GET /purchase/payables/ageing.
type PayablesAgeingQuery struct {
	TenantID tenancy.ID
	Today    time.Time
}

// PayablesAgeingHandler reads the payables ageing.
type PayablesAgeingHandler struct{ r BillReader }

// NewPayablesAgeingHandler wires the handler.
func NewPayablesAgeingHandler(r BillReader) PayablesAgeingHandler { return PayablesAgeingHandler{r: r} }

// Handle returns the buckets.
func (h PayablesAgeingHandler) Handle(ctx context.Context, q PayablesAgeingQuery) (Ageing, error) {
	return h.r.Ageing(ctx, q.TenantID, q.Today)
}

// ----- payments ----------------------------------------------------------------------

// PaymentReader is the read port behind the supplier-payment queries.
type PaymentReader interface {
	SupplierSearcher
	// ListPage reads the sort's page: up to limit rows after the cursor (the first page when it is empty), in the sort's order, by a walk under the
	// list scan budget ([pagination.ScanBudget]): fewer rows than limit, none even, with a Resume key when the walk stopped at its budget.
	ListPage(ctx context.Context, tenantID tenancy.ID, f PaymentFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (PaymentScan, error)
}

// PaymentScan is what a payments read answers: the rows, and where the read stopped when it spent its scan budget before the page filled.
type PaymentScan struct {
	Rows []PaymentRow
	// Resume is the key (the row's ID, PaidOn and AmountPaise, nothing else set) of the last entry the walk scanned, when it stopped at its
	// budget: the cursor of the next page stands on it. Nil when the walk reached the end of its index or filled the page.
	Resume *PaymentRow
}

// PaymentFilter narrows the payments list; its zero value is every payment of the company.
type PaymentFilter struct {
	SupplierID string
	Statuses   []string
	Methods    []string
	// PaidFrom and PaidTo are the inclusive ends of the paid-on range; nil is open.
	PaidFrom, PaidTo *time.Time
	// Search is the typed text resolved: a prefix of the number or the reference, or one of the suppliers whose name matched.
	Search *PaymentSearch
}

// PaymentSearch is a typed text as the list reads it: the number's and the reference's prefixes (in the case of their
// stored keys) and the suppliers whose name starts with it (none: NULL, the arm folds away).
type PaymentSearch struct {
	NumberPrefix, ReferencePrefix string
	SupplierIDs                   []string
}

// ListPaymentsQuery is the input of GET /purchase/payments.
type ListPaymentsQuery struct {
	TenantID tenancy.ID
	// Sort is the applied sort and Cursor the one issued for it.
	Sort     listquery.Sort
	Cursor   pagination.Cursor
	PageSize int
	Filter   PaymentFilter
	// Q is the typed search text ("" for none).
	Q string
}

// ListPaymentsHandler lists supplier payments in the sort's order (the payment's date, newest first, by default).
type ListPaymentsHandler struct{ r PaymentReader }

// NewListPaymentsHandler wires the handler.
func NewListPaymentsHandler(r PaymentReader) ListPaymentsHandler { return ListPaymentsHandler{r: r} }

// Handle returns one page, or [ErrSearchTooBroad] when the text names more suppliers than a list filters by.
func (h ListPaymentsHandler) Handle(ctx context.Context, q ListPaymentsQuery) (pagination.Page[PaymentRow], error) {
	f, err := h.searched(ctx, q)
	if err != nil {
		return pagination.Page[PaymentRow]{}, err
	}
	size := pagination.ClampPageSize(q.PageSize)
	scan, err := h.r.ListPage(ctx, q.TenantID, f, q.Sort, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[PaymentRow]{}, fmt.Errorf("purchase list_payments: %w", err)
	}
	bind := q.Filter.Filtered(pagination.BindTenant(pagination.ListPurchasePayments, q.TenantID), q.Q)
	var resume *pagination.Cursor
	if scan.Resume != nil {
		c := paymentCursor(q.Sort, *scan.Resume)
		resume = &c
	}
	return pagination.BuildWalkPage(scan.Rows, size, resume, bind, func(r PaymentRow) pagination.Cursor { return paymentCursor(q.Sort, r) })
}

// paymentCursor is the cursor of the page's last row: the sort it was issued for and that row's value of it (its date, or its
// amount) beside its id.
func paymentCursor(sort listquery.Sort, r PaymentRow) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: r.ID}
	if sort.Key == "amount" {
		c.Num = &r.AmountPaise
	} else {
		c.SortValue = r.PaidOn
	}
	return c
}

// GetPaymentQuery is the input of GET /purchase/payments/{id}.
type GetPaymentQuery struct {
	TenantID  tenancy.ID
	PaymentID payment.ID
}

// GetPaymentHandler reads one payment with its supplier.
type GetPaymentHandler struct {
	repo  PaymentGetter
	names SupplierNamer
}

// NewGetPaymentHandler wires the handler.
func NewGetPaymentHandler(repo PaymentGetter, names SupplierNamer) GetPaymentHandler {
	return GetPaymentHandler{repo: repo, names: names}
}

// Handle returns the payment or payment.ErrNotFound.
func (h GetPaymentHandler) Handle(ctx context.Context, q GetPaymentQuery) (PaymentView, error) {
	p, err := h.repo.GetByID(ctx, q.TenantID, q.PaymentID)
	if err != nil {
		return PaymentView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, p.SupplierID())
	if err != nil {
		return PaymentView{}, err
	}
	return PaymentView{Payment: p, SupplierName: name}, nil
}

// ----- debit notes --------------------------------------------------------------------

// DebitNoteReader is the read port behind the debit-note queries.
type DebitNoteReader interface {
	SupplierSearcher
	ListPage(ctx context.Context, tenantID tenancy.ID, supplierID string, p Page) (pagination.Page[DebitNoteRow], error)
}

// ListDebitNotesQuery is the input of GET /purchase/debit-notes.
type ListDebitNotesQuery struct {
	TenantID tenancy.ID
	Supplier string
	Page     Page
}

// ListDebitNotesHandler lists debit notes, newest first.
type ListDebitNotesHandler struct{ r DebitNoteReader }

// NewListDebitNotesHandler wires the handler.
func NewListDebitNotesHandler(r DebitNoteReader) ListDebitNotesHandler {
	return ListDebitNotesHandler{r: r}
}

// Handle returns one page.
func (h ListDebitNotesHandler) Handle(ctx context.Context, q ListDebitNotesQuery) (pagination.Page[DebitNoteRow], error) {
	p, err := resolveSearch(ctx, h.r, q.TenantID, q.Page, docnumber.KindDebitNote)
	if err != nil {
		return pagination.Page[DebitNoteRow]{}, err
	}
	return h.r.ListPage(ctx, q.TenantID, q.Supplier, p)
}

// GetDebitNoteQuery is the input of GET /purchase/debit-notes/{id}.
type GetDebitNoteQuery struct {
	TenantID tenancy.ID
	NoteID   debitnote.ID
}

// GetDebitNoteHandler reads one debit note with its supplier.
type GetDebitNoteHandler struct {
	repo  DebitNoteGetter
	names SupplierNamer
}

// NewGetDebitNoteHandler wires the handler.
func NewGetDebitNoteHandler(repo DebitNoteGetter, names SupplierNamer) GetDebitNoteHandler {
	return GetDebitNoteHandler{repo: repo, names: names}
}

// Handle returns the note or debitnote.ErrNotFound.
func (h GetDebitNoteHandler) Handle(ctx context.Context, q GetDebitNoteQuery) (DebitNoteView, error) {
	d, err := h.repo.GetByID(ctx, q.TenantID, q.NoteID)
	if err != nil {
		return DebitNoteView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, d.SupplierID())
	if err != nil {
		return DebitNoteView{}, err
	}
	return DebitNoteView{Note: d, SupplierName: name}, nil
}

// ----- job work -------------------------------------------------------------------------

// JobWorkReader is the read port behind the job-work queries.
type JobWorkReader interface {
	SupplierSearcher
	ListPage(ctx context.Context, tenantID tenancy.ID, f ChallanFilter, p Page) (pagination.Page[ChallanRow], error)
	Balances(ctx context.Context, tenantID tenancy.ID, jobWorkerID string, limit int) ([]BalanceRow, error)
	// Itc04 reads at most limit rows of each table, [ErrTooManyRows] beyond (never a silent cut).
	Itc04(ctx context.Context, tenantID tenancy.ID, from, to time.Time, limit int) (Itc04, error)
}

// ErrTooManyRows — an export does not fit its bound; ask for a shorter period (422 period_too_large).
var ErrTooManyRows = errors.New("purchase query: the period has more rows than one export holds")

// CompanyStateReader answers the company's own GST facts as Identity records them; the ITC-04 rates of
// tax by head follow from its state ([company.GST.State] applies the rule, a missing GSTIN included).
type CompanyStateReader interface {
	CompanyGST(ctx context.Context, tenantID tenancy.ID) (company.GST, error)
}

// The values of the return-due filter of the challan list.
const (
	ReturnDueSoon    = "soon"
	ReturnDueOverdue = "overdue"
)

// ChallanFilter narrows the challan list: open challans, one job worker, and the challan dates
// (SentAfter, SentBy] a zero bound leaves open.
type ChallanFilter struct {
	OpenOnly  bool
	JobWorker string
	SentAfter time.Time
	SentBy    time.Time
}

// ListChallansQuery is the input of GET /purchase/job-work. ReturnDue lists only open challans whose inputs
// are due back within [jobwork.ReturnDueSoonDays] days (soon) or by Today (overdue).
type ListChallansQuery struct {
	TenantID  tenancy.ID
	OpenOnly  bool
	JobWorker string
	ReturnDue string
	Today     time.Time
	Page      Page
}

// ListChallansHandler lists job-work challans, newest first.
type ListChallansHandler struct{ r JobWorkReader }

// NewListChallansHandler wires the handler.
func NewListChallansHandler(r JobWorkReader) ListChallansHandler { return ListChallansHandler{r: r} }

// Filter is what the reader narrows by; return_due is resolved against Today.
func (q ListChallansQuery) Filter() (ChallanFilter, error) {
	f := ChallanFilter{OpenOnly: q.OpenOnly, JobWorker: q.JobWorker}
	// inputs sent on lastDue are due back today
	lastDue := jobwork.LastSentDueBy(q.Today)
	switch q.ReturnDue {
	case "":
	case ReturnDueSoon:
		f.OpenOnly, f.SentAfter, f.SentBy = true, lastDue, jobwork.LastSentDueBy(q.Today.AddDate(0, 0, jobwork.ReturnDueSoonDays))
	case ReturnDueOverdue:
		f.OpenOnly, f.SentBy = true, lastDue
	default:
		return f, fmt.Errorf("%w: return_due", ErrInvalidFilter)
	}
	return f, nil
}

// Handle returns one page.
func (h ListChallansHandler) Handle(ctx context.Context, q ListChallansQuery) (pagination.Page[ChallanRow], error) {
	f, err := q.Filter()
	if err != nil {
		return pagination.Page[ChallanRow]{}, err
	}
	p, err := resolveSearch(ctx, h.r, q.TenantID, q.Page, docnumber.KindJobWork)
	if err != nil {
		return pagination.Page[ChallanRow]{}, err
	}
	return h.r.ListPage(ctx, q.TenantID, f, p)
}

// GetChallanQuery is the input of GET /purchase/job-work/{id}.
type GetChallanQuery struct {
	TenantID  tenancy.ID
	ChallanID jobwork.ID
}

// GetChallanHandler reads one challan with its job worker.
type GetChallanHandler struct {
	repo  ChallanGetter
	names SupplierNamer
}

// NewGetChallanHandler wires the handler.
func NewGetChallanHandler(repo ChallanGetter, names SupplierNamer) GetChallanHandler {
	return GetChallanHandler{repo: repo, names: names}
}

// Handle returns the challan or jobwork.ErrNotFound.
func (h GetChallanHandler) Handle(ctx context.Context, q GetChallanQuery) (ChallanView, error) {
	c, err := h.repo.GetByID(ctx, q.TenantID, q.ChallanID)
	if err != nil {
		return ChallanView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, c.JobWorkerID())
	if err != nil {
		return ChallanView{}, err
	}
	return ChallanView{Challan: c, JobWorkerName: name}, nil
}

// JobWorkBalancesQuery is the input of GET /purchase/job-work/balances.
type JobWorkBalancesQuery struct {
	TenantID  tenancy.ID
	JobWorker string
}

// BalancesLimit bounds the balance list.
const BalancesLimit = 1000

// JobWorkBalancesHandler reads what is with each job worker.
type JobWorkBalancesHandler struct{ r JobWorkReader }

// NewJobWorkBalancesHandler wires the handler.
func NewJobWorkBalancesHandler(r JobWorkReader) JobWorkBalancesHandler {
	return JobWorkBalancesHandler{r: r}
}

// JobWorkBalances is the balance list, at most [BalancesLimit] rows; Truncated reports that there are more.
type JobWorkBalances struct {
	Rows      []BalanceRow
	Truncated bool
}

// Handle returns the balances.
func (h JobWorkBalancesHandler) Handle(ctx context.Context, q JobWorkBalancesQuery) (JobWorkBalances, error) {
	rows, err := h.r.Balances(ctx, q.TenantID, q.JobWorker, BalancesLimit+1)
	if err != nil || len(rows) <= BalancesLimit {
		return JobWorkBalances{Rows: rows}, err
	}
	return JobWorkBalances{Rows: rows[:BalancesLimit], Truncated: true}, nil
}

// Itc04Query is the input of GET /purchase/job-work/itc-04.
type Itc04Query struct {
	TenantID tenancy.ID
	From     time.Time
	To       time.Time
}

// MaxItc04Days bounds an export (a financial year).
const MaxItc04Days = 366

// MaxItc04Rows bounds each table of one export.
const MaxItc04Rows = 10000

// Itc04Handler builds the ITC-04 return of a period.
type Itc04Handler struct {
	r       JobWorkReader
	company CompanyStateReader
}

// NewItc04Handler wires the handler.
func NewItc04Handler(r JobWorkReader, company CompanyStateReader) Itc04Handler {
	return Itc04Handler{r: r, company: company}
}

// Validate refuses a period one export does not take ([ErrInvalidFilter]). A port
// calls it to refuse before it does anything costly.
func (q Itc04Query) Validate() error {
	if q.From.IsZero() || q.To.IsZero() || q.To.Before(q.From) || q.To.Sub(q.From) > MaxItc04Days*24*time.Hour {
		return fmt.Errorf("%w: period", ErrInvalidFilter)
	}
	return nil
}

// Handle returns the sent and received tables, each table-4 row with its rates of tax by head (common/
// gsttax between the job worker's state and the company's). ErrInvalidFilter for an empty, reversed or
// over-long period; ErrTooManyRows when a table does not fit one export.
func (h Itc04Handler) Handle(ctx context.Context, q Itc04Query) (Itc04, error) {
	if err := q.Validate(); err != nil {
		return Itc04{}, err
	}
	gst, err := h.company.CompanyGST(ctx, q.TenantID)
	if err != nil {
		return Itc04{}, err
	}
	companyState, err := gst.State()
	if err != nil {
		return Itc04{}, err
	}
	out, err := h.r.Itc04(ctx, q.TenantID, q.From, q.To, MaxItc04Rows)
	if err != nil {
		return Itc04{}, err
	}
	for i := range out.Sent {
		s := &out.Sent[i]
		if s.Rates, err = gsttax.RatesFor(s.StateCode, companyState, s.GSTRateBps); err != nil {
			return Itc04{}, fmt.Errorf("purchase query: itc-04 rates: %w", err)
		}
	}
	return out, nil
}

// ----- supplier statement ------------------------------------------------------------------

// StatementReader is the read port behind the supplier statement.
type StatementReader interface {
	Statement(ctx context.Context, tenantID tenancy.ID, supplierID string, p Page) (pagination.Page[LedgerRow], error)
}

// SupplierStatementQuery is the input of GET /purchase/suppliers/{id}/statement.
type SupplierStatementQuery struct {
	TenantID   tenancy.ID
	SupplierID supplier.ID
	Page       Page
}

// SupplierStatementHandler lists one supplier's bills, payments and debit notes, newest first.
type SupplierStatementHandler struct {
	repo SupplierGetter
	r    StatementReader
}

// NewSupplierStatementHandler wires the handler.
func NewSupplierStatementHandler(repo SupplierGetter, r StatementReader) SupplierStatementHandler {
	return SupplierStatementHandler{repo: repo, r: r}
}

// Handle returns one page; supplier.ErrNotFound for a supplier that is not the company's.
func (h SupplierStatementHandler) Handle(ctx context.Context, q SupplierStatementQuery) (pagination.Page[LedgerRow], error) {
	if _, err := h.repo.GetByID(ctx, q.TenantID, q.SupplierID); err != nil {
		return pagination.Page[LedgerRow]{}, err
	}
	return h.r.Statement(ctx, q.TenantID, q.SupplierID.String(), q.Page)
}

// ----- summary ------------------------------------------------------------------------------

// SummaryReader is the read port behind the Purchase summary. It reads only the sections asked for.
type SummaryReader interface {
	Summary(ctx context.Context, tenantID tenancy.ID, today time.Time, soon time.Time, rows int, sections SummarySections) (Summary, error)
}

// SummarySections are the parts of the summary a caller may see, from its permissions: money is shown
// only to who reads money (the payables to a holder of purchase.payments.read, the billing queue to a
// holder of purchase.bills.read).
type SummarySections struct {
	Orders    bool // orders awaiting goods (purchase.orders.read)
	Billing   bool // receipts to bill, bills held (purchase.bills.read)
	Payables  bool // the ageing and the bills to pay first (purchase.payments.read)
	Materials bool // packing material below its reorder level (purchase.materials.read)
}

// SummaryQuery is the input of GET /purchase/summary.
type SummaryQuery struct {
	TenantID tenancy.ID
	Today    time.Time
	Sections SummarySections
}

// SoonDays is the window "due soon" looks ahead.
const SoonDays = 7

// SummaryRows bounds each short list of the summary.
const SummaryRows = 5

// SummaryHandler reads the Purchase summary.
type SummaryHandler struct{ r SummaryReader }

// NewSummaryHandler wires the handler.
func NewSummaryHandler(r SummaryReader) SummaryHandler { return SummaryHandler{r: r} }

// Handle returns the summary at the company's business day.
func (h SummaryHandler) Handle(ctx context.Context, q SummaryQuery) (Summary, error) {
	return h.r.Summary(ctx, q.TenantID, q.Today, q.Today.AddDate(0, 0, SoonDays), SummaryRows, q.Sections)
}

// searched is the query's filter with its typed text resolved.
func (h ListPaymentsHandler) searched(ctx context.Context, q ListPaymentsQuery) (PaymentFilter, error) {
	f := q.Filter
	if q.Q != "" {
		ids, err := h.r.SupplierIDsByName(ctx, q.TenantID, q.Q, MaxSearchSuppliers+1)
		if err != nil {
			return f, fmt.Errorf("purchase search: %w", err)
		}
		if len(ids) > MaxSearchSuppliers {
			return f, ErrSearchTooBroad
		}
		f.Search = &PaymentSearch{NumberPrefix: strings.ToUpper(q.Q), ReferencePrefix: strings.ToLower(q.Q), SupplierIDs: ids}
	}
	return f, nil
}

// Count is how many payments the list holds for q, counting no further than limit; it resumes past the list's scan budget.
// shortcut: the rows are read to be counted; add a SQL count if a company's payments make exports slow to accept.
func (h ListPaymentsHandler) Count(ctx context.Context, q ListPaymentsQuery, limit int) (int, error) {
	f, err := h.searched(ctx, q)
	if err != nil {
		return 0, err
	}
	n, cursor := 0, q.Cursor
	for {
		scan, err := h.r.ListPage(ctx, q.TenantID, f, q.Sort, cursor, limit-n)
		if err != nil {
			return 0, fmt.Errorf("purchase count_payments: %w", err)
		}
		n += len(scan.Rows)
		if scan.Resume == nil || n >= limit {
			return n, nil
		}
		cursor = paymentCursor(q.Sort, *scan.Resume)
	}
}
