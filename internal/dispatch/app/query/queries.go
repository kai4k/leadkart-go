// Package query holds Dispatch read-side handlers per TDL canon. Read
// only — no state mutation. Strict CQRS (ADR 0067): handlers return flat
// *View read models, never the ConsignmentNote aggregate; the port maps a
// View straight to its wire DTO.
package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// ErrConsignmentNoteNotFound surfaces when no note exists in the
// caller's tenant scope for the requested id / order id.
var ErrConsignmentNoteNotFound = errors.New("dispatch query: consignment note not found")

// ConsignmentNoteView is the read-side projection of a ConsignmentNote
// aggregate.
type ConsignmentNoteView struct {
	ID                 string
	TenantID           string
	OrderID            string
	CustomerLeadID     string // the order's customer lead (RG2-I2)
	OrderNumberDisplay string // SO-0412, named by Orders (RW2-2); "" when unknown
	CustomerName       string // the lead's contact name (RW2-2); "" when the lead is gone
	Status             string
	CarrierName        string
	DocketNumber       string
	BoxCount           int32
	WeightGrams        int64
	ExpectedDeliveryAt *time.Time
	DispatchedAt       *time.Time
	InTransitAt        *time.Time
	DeliveredAt        *time.Time
	FailedAt           *time.Time
	FailureReason      string
	CorrectionReason   string
	// the last dispatch attempt (design X4E §2): when it was asked, whether the answer is overdue (derived on
	// read with the injected clock, never stored) and, for dispatch_failed, why and when.
	DispatchRequestedAt *time.Time
	Stalled             bool
	DispatchFailureCode string
	DispatchFailedAt    *time.Time
	// PackedAt is the pack of the order the note serves; WithdrawnAt is the reopen (the order sent back to quotation)
	// that withdrew it, nil unless withdrawn (apply credit plan 2 T8).
	PackedAt    time.Time
	WithdrawnAt *time.Time
	// PendingRepack is a newer pack recorded while the note was dispatching (T8 re-review 2): applied if the attempt
	// fails, kept as a record if it succeeds; nil when none.
	PendingRepack         *PendingRepackView
	CreatedAt             time.Time
	CreatedByMembershipID string
	Version               int64
	// InvoiceNumber and EwayValuePaise are the order's invoice (empty until issued); EwayBill the recorded bill;
	// EwayNeeded: over the threshold and none recorded.
	InvoiceNumber  string
	EwayValuePaise int64
	EwayBill       *consignmentnote.EwayBill
	EwayNeeded     bool
}

// PendingRepackView is a pack recorded on a dispatching note: its moment and details.
type PendingRepackView struct {
	PackedAt           time.Time
	CarrierName        string
	BoxCount           int32
	WeightGrams        int64
	ExpectedDeliveryAt *time.Time
}

// NewConsignmentNoteView projects an aggregate into its read model; the list reader uses it too, so
// the list and the single read can never disagree on a field.
func NewConsignmentNoteView(cn *consignmentnote.ConsignmentNote) ConsignmentNoteView {
	return ConsignmentNoteView{
		ID:                    cn.ID().String(),
		TenantID:              cn.TenantID().String(),
		OrderID:               cn.OrderID().String(),
		CustomerLeadID:        cn.CustomerLeadID().String(),
		Status:                cn.Status().String(),
		CarrierName:           cn.CarrierName(),
		DocketNumber:          cn.DocketNumber(),
		BoxCount:              cn.BoxCount(),
		WeightGrams:           cn.WeightGrams(),
		ExpectedDeliveryAt:    cn.ExpectedDeliveryAt(),
		DispatchedAt:          cn.DispatchedAt(),
		InTransitAt:           cn.InTransitAt(),
		DeliveredAt:           cn.DeliveredAt(),
		FailedAt:              cn.FailedAt(),
		FailureReason:         cn.FailureReason(),
		CorrectionReason:      cn.CorrectionReason(),
		DispatchRequestedAt:   cn.DispatchRequestedAt(),
		DispatchFailureCode:   cn.DispatchFailureCode().String(),
		DispatchFailedAt:      cn.DispatchFailedAt(),
		PackedAt:              cn.PackedAt(),
		WithdrawnAt:           cn.WithdrawnAt(),
		PendingRepack:         pendingRepackViewOf(cn.PendingRepack()),
		CreatedAt:             cn.CreatedAt(),
		CreatedByMembershipID: cn.CreatedByMembershipID().String(),
		Version:               cn.Version(),
		InvoiceNumber:         cn.InvoiceNumber(),
		EwayValuePaise:        cn.EwayValuePaise(),
		EwayBill:              cn.EwayBill(),
		EwayNeeded:            cn.EwayNeeded(),
	}
}

// ----- GetConsignmentNote --------------------------------------------------

// GetConsignmentNoteQuery selects a single note by ID under tenant scope.
type GetConsignmentNoteQuery struct {
	TenantID          tenancy.ID
	ConsignmentNoteID consignmentnote.ID
}

// GetConsignmentNoteHandler runs the by-id read.
type GetConsignmentNoteHandler struct {
	notes ConsignmentNoteLoader
	names noteNames
}

// NewGetConsignmentNoteHandler wires the handler; [WithNames] names the note's order and customer.
func NewGetConsignmentNoteHandler(notes ConsignmentNoteLoader, opts ...Option) GetConsignmentNoteHandler {
	if notes == nil {
		panic("query: NewGetConsignmentNoteHandler notes required")
	}
	return GetConsignmentNoteHandler{notes: notes, names: newNoteNames(opts)}
}

// Handle returns the read model or [ErrConsignmentNoteNotFound].
func (h GetConsignmentNoteHandler) Handle(ctx context.Context, q GetConsignmentNoteQuery) (*ConsignmentNoteView, error) {
	if q.TenantID == "" {
		return nil, errors.New("dispatch get_consignment_note: tenant id required")
	}
	if q.ConsignmentNoteID.IsZero() {
		return nil, errors.New("dispatch get_consignment_note: consignment note id required")
	}
	cn, err := h.notes.GetByID(ctx, q.TenantID, q.ConsignmentNoteID)
	if err != nil {
		if errors.Is(err, consignmentnote.ErrNotFound) {
			return nil, ErrConsignmentNoteNotFound
		}
		return nil, fmt.Errorf("dispatch get_consignment_note: %w", err)
	}
	views := []ConsignmentNoteView{NewConsignmentNoteView(cn)}
	if err := h.names.fill(ctx, q.TenantID, views); err != nil {
		return nil, fmt.Errorf("dispatch get_consignment_note: %w", err)
	}
	return &views[0], nil
}

// ----- GetConsignmentNoteByOrder -------------------------------------------

// GetConsignmentNoteByOrderQuery selects the (zero or one) note attached
// to an order under tenant scope.
type GetConsignmentNoteByOrderQuery struct {
	TenantID tenancy.ID
	OrderID  consignmentnote.OrderID
}

// GetConsignmentNoteByOrderHandler runs the by-order read.
type GetConsignmentNoteByOrderHandler struct {
	notes OrderConsignmentNoteLoader
	names noteNames
}

// NewGetConsignmentNoteByOrderHandler wires the handler; [WithNames] names the note's order and customer.
func NewGetConsignmentNoteByOrderHandler(notes OrderConsignmentNoteLoader, opts ...Option) GetConsignmentNoteByOrderHandler {
	if notes == nil {
		panic("query: NewGetConsignmentNoteByOrderHandler notes required")
	}
	return GetConsignmentNoteByOrderHandler{notes: notes, names: newNoteNames(opts)}
}

// Handle returns the read model or [ErrConsignmentNoteNotFound].
func (h GetConsignmentNoteByOrderHandler) Handle(ctx context.Context, q GetConsignmentNoteByOrderQuery) (*ConsignmentNoteView, error) {
	if q.TenantID == "" {
		return nil, errors.New("dispatch get_consignment_note_by_order: tenant id required")
	}
	if q.OrderID.IsZero() {
		return nil, errors.New("dispatch get_consignment_note_by_order: order id required")
	}
	cn, err := h.notes.GetByOrderID(ctx, q.TenantID, q.OrderID)
	if err != nil {
		if errors.Is(err, consignmentnote.ErrNotFound) {
			return nil, ErrConsignmentNoteNotFound
		}
		return nil, fmt.Errorf("dispatch get_consignment_note_by_order: %w", err)
	}
	views := []ConsignmentNoteView{NewConsignmentNoteView(cn)}
	if err := h.names.fill(ctx, q.TenantID, views); err != nil {
		return nil, fmt.Errorf("dispatch get_consignment_note_by_order: %w", err)
	}
	return &views[0], nil
}

// pendingRepackViewOf is the read model of a pack recorded on the note; nil when none.
func pendingRepackViewOf(p *consignmentnote.Repack) *PendingRepackView {
	if p == nil {
		return nil
	}
	return &PendingRepackView{PackedAt: p.PackedAt, CarrierName: p.CarrierName, BoxCount: p.BoxCount, WeightGrams: p.WeightGrams,
		ExpectedDeliveryAt: p.ExpectedDeliveryAt}
}
