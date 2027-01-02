// Package ports holds the Dispatch module's inbound HTTP + subscriber
// adapters per ADR 0002 + the TDL hexagonal terminology canon.
//
// HTTP handlers translate request/response shapes into [app.Application]
// command + query calls. Per ADR 0046 the wire shapes here are MIRRORED
// in api/openapi.yaml — adding a route or field requires a paired spec
// update (CI-gated by the route-spec-drift test).
package ports

import "time"

// ----- Consignment-note read DTO -------------------------------------------

// ConsignmentNoteDto is the wire shape returned by the read endpoints.
type ConsignmentNoteDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version            int64      `json:"version"`
	ID                 string     `json:"id"`
	TenantID           string     `json:"tenant_id"`
	OrderID            string     `json:"order_id"`
	OrderNumberDisplay string     `json:"order_number_display"` // SO-0412 (RW2-2); "" when unknown
	CustomerName       string     `json:"customer_name"`        // the order's customer (RW2-2); "" when the lead is gone
	Status             string     `json:"status"`
	CarrierName        string     `json:"carrier_name"`
	DocketNumber       string     `json:"docket_number,omitzero"`
	BoxCount           int32      `json:"box_count"`
	WeightGrams        int64      `json:"weight_grams"`
	ExpectedDeliveryAt *time.Time `json:"expected_delivery_at,omitzero"`
	DispatchedAt       *time.Time `json:"dispatched_at,omitzero"`
	InTransitAt        *time.Time `json:"in_transit_at,omitzero"`
	DeliveredAt        *time.Time `json:"delivered_at,omitzero"`
	FailedAt           *time.Time `json:"failed_at,omitzero"`
	FailureReason      string     `json:"failure_reason,omitzero"`
	// CorrectionReason says why the note was last corrected by hand; absent when it never was.
	CorrectionReason string `json:"correction_reason,omitzero"`
	// the dispatch saga (design X4E §2): when the last attempt was asked, whether its answer is overdue (the
	// same press sends it again), and, for dispatch_failed, the refusing module's code and when.
	DispatchRequestedAt *time.Time          `json:"dispatch_requested_at,omitzero"`
	Stalled             bool                `json:"stalled,omitzero"`
	DispatchFailure     *DispatchFailureDto `json:"dispatch_failure,omitzero"`
	// PackedAt is the pack of the order the note serves; WithdrawnAt is set while the note is withdrawn (its order went
	// back to quotation; the next pack makes it pending again).
	PackedAt    time.Time  `json:"packed_at"`
	WithdrawnAt *time.Time `json:"withdrawn_at,omitzero"`
	// PendingRepack is a newer pack of the order recorded while the note was dispatching: applied when that attempt
	// fails (the note becomes pending with it), kept as a record when it succeeds; absent when none.
	PendingRepack         *PendingRepackDto `json:"pending_repack,omitzero"`
	CreatedAt             time.Time         `json:"created_at"`
	CreatedByMembershipID string            `json:"created_by_membership_id"`
	// the e-way bill rule (CGST rule 138): the order's invoice and its value of goods (absent until issued), the recorded
	// bill, and whether one is missing over ₹50,000. EwayEnforcement (warn | block) is on a single note's read only.
	InvoiceNumber   string       `json:"invoice_number,omitzero"`
	EwayValuePaise  int64        `json:"eway_value_paise,omitzero"`
	EwayBill        *EwayBillDto `json:"eway_bill,omitzero"`
	EwayNeeded      bool         `json:"eway_needed"`
	EwayEnforcement string       `json:"eway_enforcement,omitzero"`
}

// EwayBillDto is the recorded e-way bill; date and valid_until are calendar days (YYYY-MM-DD).
type EwayBillDto struct {
	Number          string    `json:"number"`
	Date            string    `json:"date"`
	ValidUntil      string    `json:"valid_until"`
	VehicleNumber   string    `json:"vehicle_number,omitzero"`
	TransporterID   string    `json:"transporter_id,omitzero"`
	TransporterName string    `json:"transporter_name,omitzero"`
	RecordedAt      time.Time `json:"recorded_at"`
}

// RecordEwayBillRequest is the body for PUT /{id}/eway-bill.
type RecordEwayBillRequest struct {
	Number          string `json:"number"`
	Date            string `json:"date"`
	ValidUntil      string `json:"valid_until"`
	VehicleNumber   string `json:"vehicle_number,omitzero"`
	TransporterID   string `json:"transporter_id,omitzero"`
	TransporterName string `json:"transporter_name,omitzero"`
}

// PendingRepackDto is a pack recorded on a dispatching note: when the order was packed again and the parcel it declared.
type PendingRepackDto struct {
	PackedAt           time.Time  `json:"packed_at"`
	CarrierName        string     `json:"carrier_name"`
	BoxCount           int32      `json:"box_count"`
	WeightGrams        int64      `json:"weight_grams"`
	ExpectedDeliveryAt *time.Time `json:"expected_delivery_at,omitzero"`
}

// DispatchFailureDto is why the last dispatch attempt failed: the code of the refusing module (one of
// order_not_invoiced, order_not_dispatchable, order_stock_mismatch, order_stock_not_held,
// order_stock_expired, payment_gate_not_met) and when.
type DispatchFailureDto struct {
	Code     string    `json:"code"`
	FailedAt time.Time `json:"failed_at"`
}

// ListConsignmentNotesResponse is the keyset envelope of GET /consignment-notes (C-3, ADR 0038).
type ListConsignmentNotesResponse struct {
	Items      []ConsignmentNoteDto `json:"items"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor,omitempty"`
	Sort       string               `json:"sort"`
}

// ----- Mutation requests + responses ---------------------------------------

// CreateConsignmentNoteRequest is the body for POST /consignment-notes.
type CreateConsignmentNoteRequest struct {
	OrderID            string     `json:"order_id"`
	CarrierName        string     `json:"carrier_name"`
	BoxCount           int32      `json:"box_count"`
	WeightGrams        int64      `json:"weight_grams"`
	ExpectedDeliveryAt *time.Time `json:"expected_delivery_at,omitzero"`
}

// CreateConsignmentNoteResponse returns the new (or pre-existing) note ID.
type CreateConsignmentNoteResponse struct {
	ConsignmentNoteID string `json:"consignment_note_id"`
	AlreadyExisted    bool   `json:"already_existed"`
}

// MarkDispatchedRequest is the body for POST /{id}/dispatch — the carrier
// docket number assigned when goods are handed over. The write records the request (the note reads
// dispatching); the order and the stock follow by event.
type MarkDispatchedRequest struct {
	DocketNumber string `json:"docket_number"`
}

// MarkFailedRequest is the body for POST /{id}/failed.
type MarkFailedRequest struct {
	Reason string `json:"reason"`
}

// AmendShipmentRequest is the body for POST /{id}/shipment-amendments.
type AmendShipmentRequest struct {
	CarrierName  string `json:"carrier_name"`
	DocketNumber string `json:"docket_number"`
	Reason       string `json:"reason"`
}

// CorrectStatusRequest is the body for POST /{id}/status-corrections. FromStatus is the status the person saw.
type CorrectStatusRequest struct {
	FromStatus string `json:"from_status"`
	Reason     string `json:"reason"`
}

// BulkDispatchRequest is the body of POST /consignment-notes/dispatches: up to 100 notes, each with the
// docket its carrier gave it.
type BulkDispatchRequest struct {
	ConsignmentNotes []BulkDispatchNoteRequest `json:"consignment_notes"`
}

// BulkDispatchNoteRequest is one note of a bulk dispatch.
type BulkDispatchNoteRequest struct {
	ConsignmentNoteID string `json:"consignment_note_id"`
	DocketNumber      string `json:"docket_number"`
}

// BulkDispatchSkippedDto is a note a bulk dispatch left as it was.
type BulkDispatchSkippedDto struct {
	ConsignmentNoteID string `json:"consignment_note_id"`
	Code              string `json:"code"`
}

// BulkDispatchResponse is how many dispatches were accepted and the notes skipped with why.
type BulkDispatchResponse struct {
	Dispatched int                      `json:"dispatched"`
	Skipped    []BulkDispatchSkippedDto `json:"skipped"`
}
