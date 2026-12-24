package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// AddressFacts is what goods leaving need of the customer lead: its name (to name it in a refusal) and
// whether it has an address and a pincode. A customer imported without them is incomplete (workbook
// importer); the courier needs both.
type AddressFacts struct {
	Name       string
	HasAddress bool
	HasPincode bool
}

// The customer fields dispatch needs (completeness codes).
const (
	fieldAddress = "address"
	fieldPincode = "pincode"
)

// require answers the first field dispatch needs that the lead misses, address then pincode, as the
// [*completeness.MissingError] of dispatch.
func (f AddressFacts) require(leadID string) error {
	field := ""
	switch {
	case !f.HasAddress:
		field = fieldAddress
	case !f.HasPincode:
		field = fieldPincode
	default:
		return nil
	}
	return &completeness.MissingError{
		Kind: completeness.KindCustomer, RecordID: leadID, RecordName: f.Name, Field: field, Action: completeness.ActionDispatch,
	}
}

// CustomerAddressReader is Dispatch's port to CRM for the moment goods leave: the address facts of the
// note's customer lead. It is a plain read (a query bridge): the handler asks it before the note's own
// transaction, never inside one.
type CustomerAddressReader interface {
	AddressFacts(ctx context.Context, tenantID tenancy.ID, leadID string) (AddressFacts, error)
}

// RequestDispatchCommand asks to dispatch a consignment note. DocketNumber is required (the dispatch
// exists to capture it).
type RequestDispatchCommand struct {
	TenantID          tenancy.ID
	ConsignmentNoteID consignmentnote.ID
	DocketNumber      string
	RequestedBy       memberid.ID
}

// RequestDispatchHandler starts the dispatch saga: the note is its initiator (design X4E §2). It records
// the request (pending or dispatch_failed → dispatching) and nothing more: Orders locks the order,
// Inventory ships the stock, and each answers by event, so the note ends dispatched or dispatch_failed.
type RequestDispatchHandler struct {
	notes        consignmentnote.Repository
	address      CustomerAddressReader
	eway         EwayRuleReader
	newAttemptID func() string
	now          func() time.Time
	stalled      consignmentnote.StallRule
}

// NewRequestDispatchHandler wires the handler. newAttemptID mints a UUID per accepted request;
// stalled is the one stall rule (messaging.SagaStalled): it decides when an unanswered request is sent again
// by the same press.
func NewRequestDispatchHandler(notes consignmentnote.Repository, address CustomerAddressReader, eway EwayRuleReader, newAttemptID func() string,
	now func() time.Time, stalled consignmentnote.StallRule,
) RequestDispatchHandler {
	if notes == nil || address == nil || eway == nil || newAttemptID == nil || now == nil || stalled == nil {
		panic("command: NewRequestDispatchHandler notes, address, eway, newAttemptID, now and stalled required")
	}
	return RequestDispatchHandler{notes: notes, address: address, eway: eway, newAttemptID: newAttemptID, now: now, stalled: stalled}
}

// Handle takes a dispatch request, in this order:
//
//  1. the docket rule, before anything is read (a 422 changes nothing);
//  2. the customer's address and pincode, through CRM's query and on no transaction: a lead that lacks
//     them is the [*completeness.MissingError] of dispatch, before the note moves;
//  3. the company's e-way rule, through the commerce policy and on no transaction;
//  4. the note's own UpdateByID (its row lock serialises concurrent presses): a pending or dispatch_failed
//     note starts a new attempt; a dispatching note with the same docket starts nothing and sends the
//     request again only when it is stalled; another docket is the domain's refusal.
//
// Each step commits on its own; there is no transaction across modules.
func (h RequestDispatchHandler) Handle(ctx context.Context, cmd RequestDispatchCommand) error {
	if err := consignmentnote.ValidateDocketNumber(cmd.DocketNumber); err != nil {
		return fmt.Errorf("request dispatch: %w", err)
	}
	cn, err := h.notes.GetByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID)
	if err != nil {
		return fmt.Errorf("request dispatch: %w", err)
	}
	// A note that can still start an attempt is checked against the customer's address. A dispatching note
	// is read too: it may fail between this read and the update below, and the new attempt must not skip it.
	var facts AddressFacts
	var checked, ewayBlocks bool
	switch cn.Status() {
	case consignmentnote.StatusPending, consignmentnote.StatusDispatching, consignmentnote.StatusDispatchFailed:
		facts, err = h.address.AddressFacts(ctx, cmd.TenantID, cn.CustomerLeadID().String())
		if err != nil {
			return fmt.Errorf("request dispatch: read the customer's address: %w", err)
		}
		if ewayBlocks, err = h.eway.EwayBlocks(ctx, cmd.TenantID); err != nil {
			return fmt.Errorf("request dispatch: read the e-way rule: %w", err)
		}
		checked = true
	}
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		prior, priorAttempt, now := cn.Status(), cn.DispatchAttemptID(), h.now()
		if prior == consignmentnote.StatusPending || prior == consignmentnote.StatusDispatchFailed {
			if !checked {
				return false, fmt.Errorf("request dispatch: %w: the note changed under the request, ask again", consignmentnote.ErrInvalidTransition)
			}
			if err := facts.require(cn.CustomerLeadID().String()); err != nil {
				return false, fmt.Errorf("request dispatch: %w", err)
			}
			if err := cn.CheckEway(ewayBlocks); err != nil {
				return false, fmt.Errorf("request dispatch: %w", err)
			}
		}
		if err := cn.RequestDispatch(h.newAttemptID(), cmd.DocketNumber, cmd.RequestedBy, now); err != nil {
			return false, fmt.Errorf("request dispatch: %w", err)
		}
		if cn.Status() != prior || cn.DispatchAttemptID() != priorAttempt {
			return true, nil
		}
		return cn.ResendDispatch(now, h.stalled), nil
	})
}
