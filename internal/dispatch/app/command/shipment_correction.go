package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// AmendShipmentCommand corrects the carrier and docket number recorded on sent goods.
type AmendShipmentCommand struct {
	TenantID          tenancy.ID
	ConsignmentNoteID consignmentnote.ID
	CarrierName       string
	DocketNumber      string
	Reason            string
}

// AmendShipmentHandler corrects a sent note's carrier and docket.
type AmendShipmentHandler struct{ notes consignmentnote.Repository }

// NewAmendShipmentHandler wires the handler.
func NewAmendShipmentHandler(notes consignmentnote.Repository) AmendShipmentHandler {
	if notes == nil {
		panic("command: NewAmendShipmentHandler notes required")
	}
	return AmendShipmentHandler{notes: notes}
}

// Handle executes the amendment.
func (h AmendShipmentHandler) Handle(ctx context.Context, cmd AmendShipmentCommand) error {
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return cn.AmendShipment(cmd.CarrierName, cmd.DocketNumber, cmd.Reason)
	})
}

// CorrectStatusCommand takes back the last status recorded on sent goods. From is the status the person saw.
type CorrectStatusCommand struct {
	TenantID          tenancy.ID
	ConsignmentNoteID consignmentnote.ID
	From              consignmentnote.Status
	Reason            string
	CorrectedBy       memberid.ID
}

// CorrectStatusHandler takes a status back.
type CorrectStatusHandler struct {
	notes  consignmentnote.Repository
	orders ShipmentReader
	now    func() time.Time
}

// NewCorrectStatusHandler wires the handler. Every dependency is required.
func NewCorrectStatusHandler(notes consignmentnote.Repository, orders ShipmentReader, now func() time.Time) CorrectStatusHandler {
	if notes == nil || orders == nil || now == nil {
		panic("command: NewCorrectStatusHandler notes, orders and now required")
	}
	return CorrectStatusHandler{notes: notes, orders: orders, now: now}
}

// Handle refuses once any goods are back: the credit note rests on what was recorded.
func (h CorrectStatusHandler) Handle(ctx context.Context, cmd CorrectStatusCommand) error {
	cn, err := h.notes.GetByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID)
	if err != nil {
		return fmt.Errorf("correct status: %w", err)
	}
	shipment, err := h.orders.OrderShipment(ctx, cmd.TenantID, cn.OrderID().String())
	if err != nil {
		return fmt.Errorf("correct status: read the order: %w", err)
	}
	if shipment.Returned {
		return fmt.Errorf("correct status: %w: goods of this order came back on a credit note", consignmentnote.ErrInvalidTransition)
	}
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		if err := cn.CorrectStatus(cmd.From, cmd.Reason, cmd.CorrectedBy, h.now()); err != nil {
			return false, fmt.Errorf("correct status: %w", err)
		}
		return true, nil
	})
}
