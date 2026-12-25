package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ConversionUndo asks to undo a conversion and records what Orders answered.
type ConversionUndo struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewConversionUndo wires the handler.
func NewConversionUndo(leads crmlead.Repository, now func() time.Time) ConversionUndo {
	if leads == nil || now == nil {
		panic("command: NewConversionUndo needs leads and now")
	}
	return ConversionUndo{leads: leads, now: now}
}

// Request starts the undo; the lead stays converted until Orders answers.
func (h ConversionUndo) Request(ctx context.Context, ref LeadRef, by string) error {
	err := h.leads.UpdateByID(ctx, ref.TenantID, ref.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, ref.OnlyAssignedTo) {
			return false, ErrLeadNotFound
		}
		err := l.RequestConversionUndo(by, h.now())
		return err == nil, err
	})
	if errors.Is(err, crmlead.ErrNotFound) {
		return ErrLeadNotFound
	}
	if err != nil {
		return fmt.Errorf("crm undo conversion: %w", err)
	}
	return nil
}

// Complete returns the lead to its earlier stage once Orders gave the customer back.
func (h ConversionUndo) Complete(ctx context.Context, tenantID tenancy.ID, id crmlead.ID, by string) error {
	err := h.leads.UpdateByID(ctx, tenantID, id, func(l *crmlead.CrmLead) (bool, error) {
		return l.CompleteConversionUndo(by, h.now()), nil
	})
	if err != nil {
		return fmt.Errorf("crm complete conversion undo: %w", err)
	}
	return nil
}

// Fail keeps the conversion and records why Orders refused.
func (h ConversionUndo) Fail(ctx context.Context, tenantID tenancy.ID, id crmlead.ID, reason string) error {
	err := h.leads.UpdateByID(ctx, tenantID, id, func(l *crmlead.CrmLead) (bool, error) {
		return l.FailConversionUndo(reason), nil
	})
	if err != nil {
		return fmt.Errorf("crm fail conversion undo: %w", err)
	}
	return nil
}
