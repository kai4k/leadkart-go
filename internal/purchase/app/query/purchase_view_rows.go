// Package query holds the Purchase query handlers: pure reads, never a write. A list reads through a
// reader port (keyset-paged, ADR 0038); a detail reads the aggregate and the names around it.
package query

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// SupplierRow is one line of the supplier list.
type SupplierRow struct {
	ID               string
	Name             string
	Kind             string
	GSTIN            string
	StateCode        string
	Phone            string
	PaymentTermsDays int
	MSMECategory     string
	Active           bool
	CreatedAt        time.Time
	// MissingFields is the supplier's gaps (completeness field codes: supplier.Presence), in order.
	MissingFields []string
}

// SupplierOption is one entry of the supplier picker.
type SupplierOption struct {
	ID        string
	Name      string
	Kind      string
	StateCode string
	Active    bool
}

// SupplierView is a supplier with what the company owes it.
type SupplierView struct {
	Supplier *supplier.Supplier
	// BalanceShown is whether the balance was read (the caller reads money).
	BalanceShown bool
	// OutstandingPaise is the sum of the supplier's open bills; OnAccountPaise the advances paid.
	OutstandingPaise int64
	OnAccountPaise   int64
}

// MaterialRow is one line of the packing-material list.
type MaterialRow struct {
	ID           string
	Name         string
	Unit         string
	HSN          string
	GSTRateBps   int
	ReorderLevel int64
	OnHand       int64
	Active       bool
	CreatedAt    time.Time
}

// MaterialOption is one entry of the packing-material picker.
type MaterialOption struct {
	ID         string
	Name       string
	Unit       string
	HSN        string
	GSTRateBps int
	OnHand     int64
	Active     bool
}

// MovementRow is one row of a material's ledger.
type MovementRow struct {
	ID          string
	Kind        string
	Quantity    int64
	OnHandAfter int64
	Reference   string
	OccurredAt  time.Time
}

// LinkedDoc is a document another document is tied to (a receipt of an order, a bill of a receipt).
type LinkedDoc struct {
	Kind   string
	ID     string
	Number int64
	// Label is a short state or reference to show beside the number.
	Label string
	// Status is the saga state of a goods receipt (pending, received, failed, ...); empty for a bill.
	Status string
}

// OrderRow is one line of the purchase-order list.
type OrderRow struct {
	ID           string
	Number       int64
	SupplierID   string
	SupplierName string
	State        string
	ExpectedOn   *time.Time
	TotalPaise   int64
	CreatedAt    time.Time
}

// OrderView is an order with its supplier's name and the receipts taken against it.
type OrderView struct {
	Order        *purchaseorder.PurchaseOrder
	SupplierName string
	Receipts     []LinkedDoc
}

// ReceiptRow is one line of the goods-receipt list.
type ReceiptRow struct {
	ID              string
	Number          int64
	SupplierID      string
	SupplierName    string
	PurchaseOrderID string
	SupplierRef     string
	ReceivedOn      time.Time
	Billing         string
	CreatedAt       time.Time
	// the saga: Status is pending | received | failed; RequestedAt is when Inventory was last asked, FailedAt when it refused
	Status      string
	Failure     goodsreceipt.Failure
	FailedAt    time.Time
	RequestedAt time.Time
}

// ReceiptView is a receipt with its supplier's name and the bills that cover it.
type ReceiptView struct {
	Receipt      *goodsreceipt.GoodsReceipt
	SupplierName string
	Bills        []LinkedDoc
	// CancelRequestedByName is who asked for the latest cancellation; empty when none was asked for.
	CancelRequestedByName string
	// HasDebitNote: a live debit note names this receipt.
	HasDebitNote bool
}

// BillRow is one line of the bill list.
type BillRow struct {
	ID               string
	Number           int64
	SupplierID       string
	SupplierName     string
	InvoiceNo        string
	BillDate         time.Time
	DueOn            time.Time
	Review           string
	Status           string
	TotalPaise       int64
	OutstandingPaise int64
	CreatedAt        time.Time
}

// BillView is a bill with its supplier's name.
type BillView struct {
	Bill         *bill.Bill
	SupplierName string
	// CancelledByName and ReceiptsReleased are filled for a cancelled bill only: who cancelled it, and whether
	// every receipt it billed has taken its quantities back.
	CancelledByName  string
	ReceiptsReleased bool
	// DebitableQty is, line by line, the units a debit note may still take; nil for a cancelled bill.
	DebitableQty []int64
}

// The kinds of payable: a purchase bill, or an opening payable (what was owed at the cut-over to LeadKart).
const (
	PayableBill        = "bill"
	PayableOpeningBill = "opening_bill"
)

// PayableRow is one open bill in the payables list, with how late it is (negative = not yet due). Kind is
// [PayableBill] or [PayableOpeningBill]; an opening has no Number (0) and its old books' number is InvoiceNo.
type PayableRow struct {
	Kind             string
	ID               string
	Number           int64
	SupplierID       string
	SupplierName     string
	InvoiceNo        string
	BillDate         time.Time
	DueOn            time.Time
	Review           string
	TotalPaise       int64
	OutstandingPaise int64
	// SupplierCreditPaise is what stands to the company's credit with the supplier and is not applied to any bill yet
	// (the sum of GET /purchase/suppliers/{id}/credits), so the list shows that a bill could be settled from it. 0 where the
	// list does not read it (the job-work summary's due bills).
	SupplierCreditPaise int64
	DaysPastDue         int
}

// Ageing is the company's payables by days past due at one day.
type Ageing struct {
	NotDue     Bucket
	Days1To15  Bucket
	Days16To30 Bucket
	Days31To60 Bucket
	Over60     Bucket
	// DueSoon is what falls due from today to the window's end (overdue excluded).
	DueSoon Bucket
}

// Bucket is a count of open bills and what they owe.
type Bucket struct {
	Count       int64
	AmountPaise int64
}

// PaymentRow is one line of the supplier-payment list.
type PaymentRow struct {
	ID             string
	Number         int64
	SupplierID     string
	SupplierName   string
	AmountPaise    int64
	Method         string
	Reference      string
	PaidOn         time.Time
	OnAccountPaise int64
	CreatedAt      time.Time
	// CancelledAt is set once the payment was cancelled (it stays listed, its money no longer counted).
	CancelledAt *time.Time
}

// PaymentView is a payment with its supplier's name.
type PaymentView struct {
	Payment      *payment.Payment
	SupplierName string
}

// DebitNoteRow is one line of the debit-note list.
type DebitNoteRow struct {
	ID                string
	Number            int64
	SupplierID        string
	SupplierName      string
	BillID            string
	Reason            string
	SupplierCreditRef string
	AmountPaise       int64
	NoteDate          time.Time
	CreatedAt         time.Time
	// the saga: Status is pending | issued | failed; RequestedAt is when Inventory was last asked, FailedAt when it refused
	Status      string
	Failure     debitnote.Failure
	FailedAt    time.Time
	RequestedAt time.Time
}

// DebitNoteView is a debit note with its supplier's name.
type DebitNoteView struct {
	Note         *debitnote.DebitNote
	SupplierName string
}

// ChallanRow is one line of the job-work challan list.
type ChallanRow struct {
	ID            string
	Number        int64
	JobWorkerID   string
	JobWorkerName string
	ChallanDate   time.Time
	State         string
	ValuePaise    int64
	CreatedAt     time.Time
}

// ChallanView is a challan with its job worker's name.
type ChallanView struct {
	Challan       *jobwork.Challan
	JobWorkerName string
}

// BalanceRow is what one job worker holds of one material.
type BalanceRow struct {
	JobWorkerID       string
	JobWorkerName     string
	MaterialID        string
	Description       string
	UQC               string
	QtySent           int64
	QtyReturned       int64
	QtyConsumed       int64
	QtyLost           int64
	Balance           int64
	OldestChallanDate *time.Time
}

// LedgerOpeningOnAccount is the statement kind of an on-account payment of the old books (an opening payable
// of kind on_account: a debit, money paid the supplier that was never set against a bill; lane OA).
const LedgerOpeningOnAccount = "opening_on_account"

// LedgerRow is one entry of a supplier's statement: a bill (credit), a payment or a debit note (debit), or an
// opening payable (`opening_bill`: owed is a credit, an advance paid a debit; DocNumber its old number).
// A cancelled bill, payment or debit note stays, with a `bill_cancellation` / `payment_cancellation` /
// `debit_note_cancellation` entry that reverses it.
type LedgerRow struct {
	Kind        string
	DocNumber   string
	DocID       string
	Number      int64
	DocDate     time.Time
	DebitPaise  int64
	CreditPaise int64
	CreatedAt   time.Time
}

// Itc04Sent is one row of ITC-04 table 4: goods sent to a job worker.
type Itc04Sent struct {
	ChallanNo   string
	ChallanDate time.Time
	GSTIN       string
	StateCode   string
	JobWorker   string
	LineNo      int
	Description string
	HSN         string
	UQC         string
	Qty         int64
	ValuePaise  int64
	// GSTRateBps and GoodsType are stamped from the material master; Rates are the rate of each head
	// between the job worker's state and the company's (CGST + SGST within one state, IGST otherwise).
	GSTRateBps int
	GoodsType  string
	Rates      gsttax.Rates
}

// Itc04Received is one row of ITC-04 table 5A: goods received back from a job worker.
type Itc04Received struct {
	ChallanNo   string
	ChallanDate time.Time
	GSTIN       string
	StateCode   string
	JobWorker   string
	ReceiptNo   int
	ReceivedOn  time.Time
	ReceiptRef  string
	// JobWorkerChallanDate is the date of the job worker's challan; NatureOfJobWork what it did.
	JobWorkerChallanDate time.Time
	NatureOfJobWork      string
	LineNo               int
	Description          string
	HSN                  string
	UQC                  string
	QtyReturned          int64
	QtyConsumed          int64
	QtyLost              int64
}

// Itc04 is the return of goods sent to and received from job workers for a period.
type Itc04 struct {
	From     time.Time
	To       time.Time
	Sent     []Itc04Sent
	Received []Itc04Received
}

// Summary is the Purchase landing: what waits to be received, billed and paid. It is also the data the
// Home facts for the owner, the office and accounts are built from.
type Summary struct {
	// Sections are the parts that were read (the caller's permissions); the rest are zero.
	Sections              SummarySections
	OrdersAwaiting        int64
	OrdersLate            int64
	OrdersDueToday        int64
	ReceiptsToBill        int64
	BillsHeld             int64
	MaterialsBelowReorder int64
	Ageing                Ageing
	// Awaiting lists the first orders awaiting goods; Due lists the bills to pay first.
	Awaiting []OrderRow
	Due      []PayableRow
}

// MaterialStock is a material with its recent ledger, the detail of the packing-material app.
type MaterialStock struct {
	Material *material.Material
}
