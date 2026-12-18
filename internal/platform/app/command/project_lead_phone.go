package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// LeadPhone is the number one CRM lead of a company holds ("" when it holds none).
type LeadPhone struct {
	LeadID    string
	PhoneE164 string
}

// LeadPhoneRecorder is the platform's own record of which numbers each company's CRM holds, keyed by a stand-in of the number
// (never the number itself), written from the CRM's events.
type LeadPhoneRecorder interface {
	// Upsert records the leads' numbers for the company: one row per lead, replaced by a later call; a call older than the row
	// is a no-op for it, so events arriving out of order settle on the newest.
	Upsert(ctx context.Context, tenantID platformlead.TenantID, rows []LeadPhone, at time.Time) error
}

// CrmPhoneChecker answers the in-CRM question the purchase asks.
type CrmPhoneChecker interface {
	// Holds reports whether a lead of the company's CRM holds the number of the marketplace lead.
	Holds(ctx context.Context, tenant platformlead.TenantID, lead platformlead.ID) (bool, error)
}

// ProjectLeadPhonesCommand is what a CRM event says about a company's leads' numbers.
type ProjectLeadPhonesCommand struct {
	TenantID platformlead.TenantID
	Leads    []LeadPhone
	// At is when the CRM recorded it (the event's time); zero means now.
	At time.Time
}

// ProjectLeadPhonesHandler keeps the "already in your CRM" projection: a replay, or an older event than the row, changes nothing.
type ProjectLeadPhonesHandler struct {
	projection LeadPhoneRecorder
	now        func() time.Time
}

// NewProjectLeadPhonesHandler wires the handler.
func NewProjectLeadPhonesHandler(projection LeadPhoneRecorder, now func() time.Time) ProjectLeadPhonesHandler {
	if now == nil {
		panic("command: NewProjectLeadPhonesHandler now required")
	}
	return ProjectLeadPhonesHandler{projection: projection, now: now}
}

// Handle records the numbers.
func (h ProjectLeadPhonesHandler) Handle(ctx context.Context, cmd ProjectLeadPhonesCommand) error {
	if len(cmd.Leads) == 0 {
		return nil
	}
	if _, err := uuid.Parse(cmd.TenantID.String()); err != nil {
		return fmt.Errorf("project lead phones: tenant id: %w", err)
	}
	for _, l := range cmd.Leads {
		if _, err := uuid.Parse(l.LeadID); err != nil {
			return fmt.Errorf("project lead phones: lead id: %w", err)
		}
	}
	at := cmd.At
	if at.IsZero() {
		at = h.now()
	}
	if err := h.projection.Upsert(ctx, cmd.TenantID, cmd.Leads, at); err != nil {
		return fmt.Errorf("project lead phones: %w", err)
	}
	return nil
}
