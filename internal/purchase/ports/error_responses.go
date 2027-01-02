package ports

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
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

// refusal maps one domain sentinel to its HTTP answer: 404 for a missing record, 409 for a state or
// quantity conflict, 422 for a refused input. The detail is the error's own text unless the sentinel is
// only a class (an ErrInvalid wraps its field-named message).
type refusal struct {
	target error
	status int
	code   string
}

// refusals is searched in order with errors.Is. Specific sentinels come first, the per-aggregate
// ErrInvalid classes last.
var refusals = []refusal{
	{supplier.ErrNotFound, http.StatusNotFound, "supplier_not_found"},
	{supplier.ErrGSTINTaken, http.StatusConflict, "gstin_taken"},
	{supplier.ErrAlreadyActive, http.StatusConflict, "supplier_already_active"},
	{supplier.ErrAlreadyInactive, http.StatusConflict, "supplier_already_inactive"},
	{command.ErrSupplierInactive, http.StatusUnprocessableEntity, "supplier_inactive"},
	{command.ErrWrongSupplier, http.StatusUnprocessableEntity, "supplier_mismatch"},
	{command.ErrBillNotOfSupplier, http.StatusUnprocessableEntity, "supplier_mismatch"},
	{command.ErrBatchNotOfSupplier, http.StatusUnprocessableEntity, "batch_not_from_supplier"},
	{command.ErrBillLineRequired, http.StatusUnprocessableEntity, "bill_line_required"},
	{material.ErrNotFound, http.StatusNotFound, "material_not_found"},
	{material.ErrNameTaken, http.StatusConflict, "material_name_taken"},
	{material.ErrInsufficientStock, http.StatusConflict, "insufficient_material_stock"},
	{material.ErrInactive, http.StatusUnprocessableEntity, "material_inactive"},
	{material.ErrAlreadyActive, http.StatusConflict, "material_already_active"},
	{material.ErrAlreadyInactive, http.StatusConflict, "material_already_inactive"},
	{purchaseorder.ErrNotFound, http.StatusNotFound, "purchase_order_not_found"},
	{purchaseorder.ErrNotReceivable, http.StatusConflict, "po_not_receivable"},
	{purchaseorder.ErrOverReceipt, http.StatusConflict, "over_receipt"},
	{purchaseorder.ErrInvalidTransition, http.StatusConflict, "invalid_state_transition"},
	{command.ErrItemMismatch, http.StatusUnprocessableEntity, "item_mismatch"},
	{command.ErrProductNotFound, http.StatusUnprocessableEntity, "product_not_found"},
	{command.ErrProductInactive, http.StatusUnprocessableEntity, "product_inactive"},
	{command.ErrBatchMismatch, http.StatusConflict, "batch_mismatch"},
	{command.ErrBatchExpired, http.StatusConflict, "batch_expired"},
	{command.ErrBatchInvalid, http.StatusUnprocessableEntity, "invalid_batch"},
	{command.ErrNotQuarantined, http.StatusConflict, "not_quarantined"},
	{command.ErrBatchNotFound, http.StatusNotFound, "batch_not_found"},
	{goodsreceipt.ErrNotFound, http.StatusNotFound, "goods_receipt_not_found"},
	{goodsreceipt.ErrOverBilled, http.StatusConflict, "over_billed"},
	{goodsreceipt.ErrNotPending, http.StatusConflict, "not_pending"},
	{goodsreceipt.ErrNotReceived, http.StatusConflict, "receipt_not_received"},
	{goodsreceipt.ErrBilled, http.StatusConflict, "receipt_billed"},
	{goodsreceipt.ErrAlreadyCancelled, http.StatusConflict, "already_cancelled"},
	{goodsreceipt.ErrCancelInProgress, http.StatusConflict, "cancel_in_progress"},
	{goodsreceipt.ErrNotCancelling, http.StatusConflict, "not_cancelling"},
	{debitnote.ErrNotPending, http.StatusConflict, "not_pending"},
	{debitnote.ErrNotIssued, http.StatusConflict, "debit_note_not_issued"},
	{debitnote.ErrCancelled, http.StatusConflict, "debit_note_cancelled"},
	{debitnote.ErrCreditApplied, http.StatusConflict, "debit_note_credit_applied"},
	{debitnote.ErrFailed, http.StatusConflict, "debit_note_failed"},
	{command.ErrReceiptDebited, http.StatusConflict, "receipt_has_debit_note"},
	{command.ErrReceiptNotReceived, http.StatusConflict, "receipt_not_received"},
	{bill.ErrNotFound, http.StatusNotFound, "bill_not_found"},
	{bill.ErrDuplicate, http.StatusConflict, "duplicate_bill"},
	{bill.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
	{bill.ErrNeedsReview, http.StatusConflict, "bill_held"},
	{bill.ErrNotHeld, http.StatusConflict, "bill_not_held"},
	{bill.ErrStale, http.StatusConflict, "version_conflict"},
	{bill.ErrNothingToAccept, http.StatusConflict, "no_variance_to_accept"},
	{bill.ErrOwnBill, http.StatusForbidden, "own_bill"},
	{bill.ErrHasSettlements, http.StatusConflict, "bill_has_settlements"},
	{bill.ErrAlreadyCancelled, http.StatusConflict, "already_cancelled"},
	{bill.ErrCancelled, http.StatusConflict, "bill_cancelled"},
	{openingpayable.ErrNotFound, http.StatusNotFound, "opening_payable_not_found"},
	{openingpayable.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
	{openingpayable.ErrSettled, http.StatusConflict, "opening_payable_settled"},
	{openingpayable.ErrCancelled, http.StatusConflict, "opening_payable_cancelled"},
	{payment.ErrNotFound, http.StatusNotFound, "payment_not_found"},
	{creditapplication.ErrNotFound, http.StatusNotFound, "credit_application_not_found"},
	{creditapplication.ErrExceedsCredit, http.StatusConflict, settlement.CodeExceedsCredit},
	{creditapplication.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
	{creditapplication.ErrNotSameParty, http.StatusUnprocessableEntity, settlement.CodeNotSameParty},
	{creditapplication.ErrTargetNotOpen, http.StatusConflict, settlement.CodeTargetNotOpen},
	{creditapplication.ErrSourceNotCredit, http.StatusConflict, settlement.CodeSourceNotCredit},
	{creditapplication.ErrAlreadyReversed, http.StatusConflict, settlement.CodeAlreadyReversed},
	{creditapplication.ErrNotReversible, http.StatusConflict, settlement.CodeReversalNotReversible},
	{creditapplication.ErrAppliedBeforeDocument, http.StatusUnprocessableEntity, settlement.CodeAppliedBeforeDocument},
	{settlement.ErrImportNotFound, http.StatusNotFound, settlement.CodeImportNotFound},
	{settlement.ErrNothingToApply, http.StatusConflict, settlement.CodeNothingToApply},
	// after the apply-credit rows: a cancelled payment offered as a source is source_not_credit, its own refusal
	{payment.ErrAlreadyCancelled, http.StatusConflict, settlement.CodeAlreadyCancelled},
	{payment.ErrDuplicateReference, http.StatusConflict, settlement.CodePaymentDuplicateReference},
	{debitnote.ErrNotFound, http.StatusNotFound, "debit_note_not_found"},
	{debitnote.ErrCreditNoteRecorded, http.StatusConflict, "credit_note_recorded"},
	{jobwork.ErrNotFound, http.StatusNotFound, "job_work_not_found"},
	{jobwork.ErrClosed, http.StatusConflict, "job_work_closed"},
	{jobwork.ErrOverReceived, http.StatusConflict, "over_received"},
	{jobwork.ErrCancelled, http.StatusConflict, "job_work_cancelled"},
	{jobwork.ErrHasReceipts, http.StatusConflict, "job_work_has_receipts"},
	{jobwork.ErrReceiptNotFound, http.StatusNotFound, "job_work_receipt_not_found"},
	{jobwork.ErrReceiptCancelled, http.StatusConflict, "job_work_receipt_cancelled"},
	{query.ErrInvalidMissingFilter, http.StatusBadRequest, errCodeInvalidMissingFilter},
	{query.ErrInvalidFilter, http.StatusBadRequest, errCodeInvalidFilter},
	{query.ErrSearchTooBroad, http.StatusBadRequest, "search_too_broad"},
	{query.ErrTooManyRows, http.StatusUnprocessableEntity, "period_too_large"},
	{command.ErrReceiptNotOfJobWorker, http.StatusUnprocessableEntity, "receipt_mismatch"},
	{supplier.ErrInvalid, http.StatusUnprocessableEntity, "invalid_supplier"},
	{material.ErrInvalid, http.StatusUnprocessableEntity, "invalid_material"},
	{purchaseorder.ErrInvalid, http.StatusUnprocessableEntity, "invalid_purchase_order"},
	{goodsreceipt.ErrInvalid, http.StatusUnprocessableEntity, "invalid_goods_receipt"},
	{bill.ErrInvalid, http.StatusUnprocessableEntity, "invalid_bill"},
	{openingpayable.ErrInvalid, http.StatusUnprocessableEntity, "invalid_opening_payable"},
	{payment.ErrInvalid, http.StatusUnprocessableEntity, "invalid_payment"},
	{creditapplication.ErrInvalid, http.StatusUnprocessableEntity, "invalid_credit_application"},
	{debitnote.ErrInvalid, http.StatusUnprocessableEntity, "invalid_debit_note"},
	{jobwork.ErrInvalid, http.StatusUnprocessableEntity, "invalid_job_work"},
}

// moneyInputClasses are the credit and money aggregates whose field refusal answers like orders'
// ([httpanswer.WriteInputRefusal]: 422 validation_failed errors[field] = [code], a text past its limit its own code);
// a bare class refusal of theirs, and every other class, keeps its row's code.
var moneyInputClasses = []error{payment.ErrInvalid, creditapplication.ErrInvalid, openingpayable.ErrInvalid, debitnote.ErrInvalid}

// writeRefusal answers a failed command or query: a known sentinel maps through [refusals] (a field refusal of a
// [moneyInputClasses] aggregate answers per field); any other refused input answers through
// [httpanswer.WriteInputRefusal]; anything else is logged and answers 500.
func writeRefusal(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	if writeExtendedRefusal(w, err) {
		return
	}
	if completenesshttp.WriteProblem(w, err) { // a product without a GST rate (H2), a company without a GSTIN (M5), a supplier without a licence it needs (c2)
		return
	}
	if f, ok := refusalFor(err); ok {
		if slices.Contains(moneyInputClasses, f.target) && httpanswer.WriteInputRefusal(w, err) {
			return
		}
		httpanswer.WriteProblem(w, f.status, f.code, err.Error())
		return
	}
	if httpanswer.WriteInputRefusal(w, err) {
		return
	}
	log.ErrorContext(r.Context(), "purchase: "+op, "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
}

// refusalFor is the first row of [refusals] whose sentinel err wraps.
func refusalFor(err error) (refusal, bool) {
	for _, f := range refusals {
		if errors.Is(err, f.target) {
			return f, true
		}
	}
	return refusal{}, false
}

// ComputedPartsDto is the computed total of a bill, part by part: lines + taxable charges + exempt charges + tax +
// TCS + round-off = total (discount_paise is already off the lines).
type ComputedPartsDto struct {
	LinesTaxablePaise   int64 `json:"lines_taxable_paise"`
	DiscountPaise       int64 `json:"discount_paise"`
	ChargesTaxablePaise int64 `json:"charges_taxable_paise"`
	ChargesExemptPaise  int64 `json:"charges_exempt_paise"`
	TaxPaise            int64 `json:"tax_paise"`
	TCSPaise            int64 `json:"tcs_paise"`
	RoundOffPaise       int64 `json:"round_off_paise"`
	TotalPaise          int64 `json:"total_paise"`
}

// TotalMismatchProblem is the 422 invoice_total_mismatch answer: the RFC 9457 body with both totals, so
// the form can say which figure to check.
type TotalMismatchProblem struct {
	httpanswer.Problem
	InvoiceTotalPaise  int64 `json:"invoice_total_paise"`
	ComputedTotalPaise int64 `json:"computed_total_paise"`
	// TolerancePaise is the company's purchase.invoice_total_tolerance_paise the two were judged by.
	TolerancePaise int64 `json:"tolerance_paise"`
	// Computed is how the computed total is made up.
	Computed ComputedPartsDto `json:"computed"`
}

// writeExtendedRefusal answers the refusals whose body carries members of its own (RFC 9457
// extensions); it reports whether it answered.
func writeExtendedRefusal(w http.ResponseWriter, err error) bool {
	// first: a line's refusal wraps a sentinel the table knows, and the table would answer it without the line
	if le, ok := errors.AsType[*settlement.LineError](err); ok {
		f, known := refusalFor(le.Err)
		if !known {
			return false
		}
		httpanswer.WriteFieldProblem(w, f.status, f.code, err.Error(),
			map[string][]string{fmt.Sprintf("applications[%d].%s", le.Index, le.Field): {f.code}})
		return true
	}
	if used, ok := errors.AsType[*command.MaterialUsedError](err); ok {
		const code = "material_used"
		httpanswer.WriteFieldProblem(w, http.StatusConflict, code, err.Error(), map[string][]string{fmt.Sprintf("lines[%d]", used.Line): {code}})
		return true
	}
	var mm *bill.TotalMismatchError
	if errors.As(err, &mm) {
		const code = "invoice_total_mismatch"
		status := http.StatusUnprocessableEntity
		httpanswer.WriteJSON(w, status, TotalMismatchProblem{
			Problem: httpanswer.Problem{Type: httpanswer.ProblemType(code), Title: http.StatusText(status), Status: status,
				Detail: mm.Error(), Error: code, Message: mm.Error()},
			InvoiceTotalPaise: mm.InvoiceTotalPaise, ComputedTotalPaise: mm.ComputedTotalPaise, TolerancePaise: mm.TolerancePaise,
			Computed: ComputedPartsDto(mm.Parts)})
		return true
	}
	if errors.Is(err, bill.ErrTCSTooHigh) {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, map[string][]string{"tcs_paise": {"tcs_too_high"}})
		return true
	}
	if le, ok := errors.AsType[*command.LineError](err); ok {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed,
			map[string][]string{fmt.Sprintf("lines[%d].%s", le.Index, le.Field): {le.Code}})
		return true
	}
	if lr, ok := errors.AsType[*supplier.LicenceRequiredError](err); ok {
		errs := make(map[string][]string, len(lr.Fields))
		for _, f := range lr.Fields {
			errs[f] = []string{errCodeLicenceRequired}
		}
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, errs)
		return true
	}
	var dup *goodsreceipt.DuplicateError
	if errors.As(err, &dup) {
		const code = "duplicate_receipt"
		status := http.StatusConflict
		msg := "this delivery (the supplier's challan and line) is already booked"
		body := DuplicateReceiptProblem{Problem: httpanswer.Problem{Type: httpanswer.ProblemType(code), Title: http.StatusText(status), Status: status,
			Detail: msg, Error: code, Message: msg}}
		if dup.NumberSeq > 0 {
			body.ExistingNumber = docnumber.Format(docnumber.KindGoodsReceipt, dup.NumberSeq)
		}
		httpanswer.WriteJSON(w, status, body)
		return true
	}
	return false
}

// DuplicateReceiptProblem is the 409 duplicate_receipt answer: the RFC 9457 body with the number of the
// receipt that booked the delivery (PUR-I7).
type DuplicateReceiptProblem struct {
	httpanswer.Problem
	ExistingNumber string `json:"existing_number,omitzero"`
}

// isNotFound reports whether err is the not-found answer of a read (the 204 rule of ADR 0074 treats it
// as the GET's own visibility working, not a fault).
func isNotFound(err error) bool {
	for _, f := range refusals {
		if f.status == http.StatusNotFound && errors.Is(err, f.target) {
			return true
		}
	}
	return false
}
