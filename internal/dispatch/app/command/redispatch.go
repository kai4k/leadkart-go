package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// Shipment is what Dispatch asks of the note's order. The zero value (an order it does not have) allows neither.
type Shipment struct {
	// AwaitsNote: the goods are packed and have not left, so a note may be opened by hand.
	AwaitsNote bool
	// OutAndUnreturned: the goods were sent and none has been taken back by a credit note.
	OutAndUnreturned bool
	// Returned: some goods of the order came back on a credit note.
	Returned bool
}

// ShipmentReader is Dispatch's port to Orders, a plain read asked before the note's own transaction.
type ShipmentReader interface {
	OrderShipment(ctx context.Context, tenantID tenancy.ID, orderID string) (Shipment, error)
}

// RedispatchCommand sends a failed note's goods again on the same invoice.
type RedispatchCommand struct {
	TenantID          tenancy.ID
	ConsignmentNoteID consignmentnote.ID
	DocketNumber      string
	RequestedBy       memberid.ID
}

// RedispatchHandler moves a failed note back to dispatched. Only the note changes: the stock left and the
// invoice was issued with the first dispatch.
type RedispatchHandler struct {
	notes   consignmentnote.Repository
	address CustomerAddressReader
	eway    EwayRuleReader
	orders  ShipmentReader
	now     func() time.Time
}

// NewRedispatchHandler wires the handler. Every dependency is required.
func NewRedispatchHandler(notes consignmentnote.Repository, address CustomerAddressReader, eway EwayRuleReader, orders ShipmentReader,
	now func() time.Time,
) RedispatchHandler {
	if notes == nil || address == nil || eway == nil || orders == nil || now == nil {
		panic("command: NewRedispatchHandler notes, address, eway, orders and now required")
	}
	return RedispatchHandler{notes: notes, address: address, eway: eway, orders: orders, now: now}
}

// Handle refuses once any goods are back (the credit note is then the way to end the sale).
// A credit note committing between this read and the note's update is not seen. Accepted: no lock
// spans modules (ADR 0085), and closing it takes a saga across Orders and Dispatch (ADR 0086).
func (h RedispatchHandler) Handle(ctx context.Context, cmd RedispatchCommand) error {
	if err := consignmentnote.ValidateDocketNumber(cmd.DocketNumber); err != nil {
		return fmt.Errorf("redispatch: %w", err)
	}
	cn, err := h.notes.GetByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID)
	if err != nil {
		return fmt.Errorf("redispatch: %w", err)
	}
	facts, err := h.address.AddressFacts(ctx, cmd.TenantID, cn.CustomerLeadID().String())
	if err != nil {
		return fmt.Errorf("redispatch: read the customer's address: %w", err)
	}
	ewayBlocks, err := h.eway.EwayBlocks(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("redispatch: read the e-way rule: %w", err)
	}
	shipment, err := h.orders.OrderShipment(ctx, cmd.TenantID, cn.OrderID().String())
	if err != nil {
		return fmt.Errorf("redispatch: read the order: %w", err)
	}
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		prior := cn.Status()
		if prior == consignmentnote.StatusFailed {
			if !shipment.OutAndUnreturned {
				return false, fmt.Errorf("redispatch: %w: the goods are not out, or some came back on a credit note", consignmentnote.ErrInvalidTransition)
			}
			if err := facts.require(cn.CustomerLeadID().String()); err != nil {
				return false, fmt.Errorf("redispatch: %w", err)
			}
			if err := cn.CheckEway(ewayBlocks); err != nil {
				return false, fmt.Errorf("redispatch: %w", err)
			}
		}
		if err := cn.Redispatch(cmd.DocketNumber, cmd.RequestedBy, h.now()); err != nil {
			return false, fmt.Errorf("redispatch: %w", err)
		}
		return cn.Status() != prior, nil
	})
}
