package query

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

// What another module prints of a Purchase document and cannot work out itself: its number and the
// business day an instant falls on.

// PurchaseOrderNumber is the printed number of the seq-th purchase order.
func PurchaseOrderNumber(seq int64) string { return docnumber.Format(docnumber.KindPurchaseOrder, seq) }

// DebitNoteNumber is the printed number of the seq-th debit note.
func DebitNoteNumber(seq int64) string { return docnumber.Format(docnumber.KindDebitNote, seq) }

// ChallanNumber is the printed number of the seq-th job-work challan.
func ChallanNumber(seq int64) string { return docnumber.Format(docnumber.KindJobWork, seq) }

// PrintDay is the company's business day at the instant t.
func PrintDay(t time.Time) time.Time { return company.BusinessDay(t) }
