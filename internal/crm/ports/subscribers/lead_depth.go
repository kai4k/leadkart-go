package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// CI-stable handler names of the lead-depth subscribers. DO NOT rename.
const (
	HandlerMergedLeadReminders    = "crm.subscribers.MoveRemindersOfMergedLead"
	HandlerUndoneConversion       = "crm.subscribers.CancelMatureReminderOfUndoneConversion"
	HandlerConversionUndoAccepted = "crm.subscribers.CompleteConversionUndo"
	HandlerConversionUndoRefused  = "crm.subscribers.FailConversionUndo"
)

// arch-test:idempotency-via-natural-key-precheck — only PENDING reminders of the named lead are changed, each under
// its row lock, and an undo is completed or failed only while one is pending; a redelivery changes nothing.

// LeadDepthSubscriber follows up a merge and an undone conversion.
type LeadDepthSubscriber struct {
	followUps command.LeadFollowUps
	undo      command.ConversionUndo
}

// NewLeadDepthSubscriber wires the subscriber.
func NewLeadDepthSubscriber(followUps command.LeadFollowUps, undo command.ConversionUndo) *LeadDepthSubscriber {
	return &LeadDepthSubscriber{followUps: followUps, undo: undo}
}

// HandleMerged is the typed handler for `crm.leads_merged.v1`.
func (s *LeadDepthSubscriber) HandleMerged(ctx context.Context, e *integrationevents.CrmLeadsMergedV1) error {
	if err := s.followUps.MoveMerged(ctx, tenancy.ID(e.TenantIDClaim.String()), crmlead.ID(e.WinnerID.String()),
		crmlead.ID(e.LoserID.String()), e.MergedByMembershipID.String()); err != nil {
		return fmt.Errorf("crm subscribers: move reminders of a merged lead: %w", err)
	}
	return nil
}

// HandleUndone is the typed handler for `crm.lead_conversion_undone.v1`.
func (s *LeadDepthSubscriber) HandleUndone(ctx context.Context, e *integrationevents.CrmLeadConversionUndoneV1) error {
	if err := s.followUps.CancelMature(ctx, tenancy.ID(e.TenantIDClaim.String()), crmlead.ID(e.LeadID.String()), e.UndoneByMembershipID.String()); err != nil {
		return fmt.Errorf("crm subscribers: cancel the mature reminder of an undone conversion: %w", err)
	}
	return nil
}

// HandleAccountClosed is the typed handler for `orders.customer_account_closed.v1`.
func (s *LeadDepthSubscriber) HandleAccountClosed(ctx context.Context, e *ordersevents.OrdersCustomerAccountClosedV1) error {
	if err := s.undo.Complete(ctx, tenancy.ID(e.TenantIDClaim.String()), crmlead.ID(e.LeadID.String()), e.RequestedByMembershipID.String()); err != nil {
		return fmt.Errorf("crm subscribers: complete a conversion undo: %w", err)
	}
	return nil
}

// HandleAccountCloseRefused is the typed handler for `orders.customer_account_close_refused.v1`.
func (s *LeadDepthSubscriber) HandleAccountCloseRefused(ctx context.Context, e *ordersevents.OrdersCustomerAccountCloseRefusedV1) error {
	if err := s.undo.Fail(ctx, tenancy.ID(e.TenantIDClaim.String()), crmlead.ID(e.LeadID.String()), e.Reason); err != nil {
		return fmt.Errorf("crm subscribers: fail a conversion undo: %w", err)
	}
	return nil
}
